// Waxpeer CS2 repricer: keeps each of your listings one cent under the cheapest other listing, never below its floor.
//
//	WAXPEER_API_KEY=... go run .            # dry run: logs the price changes, changes nothing
//	WAXPEER_API_KEY=... DRY_RUN=0 go run .  # changes prices for real
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	game          = "csgo"
	undercutUSD   = 0.01                  // how far under the cheapest other listing to go
	maxDrop       = 0.10                  // never more than 10% below the price a listing had when the bot first saw it
	checkEverySec = 150                   // a listing's price can change twice per 120 seconds
	stateFile     = "repricer-state.json" // remembers each listing's floor across restarts
)

// Optional: never below this price, by item name.
var floorsUSD = map[string]float64{
	// "AK-47 | Redline (Field-Tested)": 30,
}

var (
	apiURL = envOr("WAXPEER_API_URL", "https://api.waxpeer.com")
	apiKey = os.Getenv("WAXPEER_API_KEY")
	dryRun = os.Getenv("DRY_RUN") != "0"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func usd(units int64) string { return fmt.Sprintf("$%.2f", float64(units)/1000) }

func toUnits(dollars float64) int64 { return int64(math.Round(dollars * 1000)) }

// ID accepts an id sent either as a JSON string or as a number.
type ID string

func (id *ID) UnmarshalJSON(b []byte) error {
	*id = ID(strings.Trim(string(b), `"`))
	return nil
}

type Listing struct {
	ItemID ID     `json:"item_id"`
	Name   string `json:"name"`
	Price  int64  `json:"price"`
	Escrow bool   `json:"escrow"`
}

var client = &http.Client{Timeout: 30 * time.Second}

func api(method, path string, params url.Values, body, out any) error {
	params.Set("api", apiKey)
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	for range 5 {
		req, _ := http.NewRequest(method, apiURL+path+"?"+params.Encode(), bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			// The error text holds the URL, and the URL holds the API key.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return fmt.Errorf("%s: %w", path, err)
		}
		if res.StatusCode == http.StatusTooManyRequests {
			res.Body.Close()
			wait, _ := strconv.ParseFloat(res.Header.Get("Retry-After"), 64)
			if wait <= 0 {
				wait = 10
			}
			time.Sleep(time.Duration(wait * float64(time.Second)))
			continue
		}
		defer res.Body.Close()
		if res.StatusCode >= 300 {
			return fmt.Errorf("%s: HTTP %d", path, res.StatusCode)
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	return fmt.Errorf("%s: still rate limited", path)
}

func myListings() ([]Listing, error) {
	var data struct {
		Success bool      `json:"success"`
		Msg     string    `json:"msg"`
		Items   []Listing `json:"items"`
	}
	if err := api("GET", "/v1/list-items-steam", url.Values{"game": {game}}, nil, &data); err != nil {
		return nil, err
	}
	if !data.Success {
		return nil, fmt.Errorf("/v1/list-items-steam: %s", data.Msg)
	}
	return data.Items, nil
}

// cheapestOthers returns the cheapest listing of each name that is not one of yours.
func cheapestOthers(names []string, mine map[ID]bool) (map[string]int64, error) {
	cheapest := map[string]int64{}
	for i := 0; i < len(names); i += 50 {
		var data struct {
			Items []Listing `json:"items"`
		}
		params := url.Values{"game": {game}, "names": names[i:min(i+50, len(names))]}
		if err := api("GET", "/v1/search-items-by-name", params, nil, &data); err != nil {
			return nil, err
		}
		for _, it := range data.Items {
			if mine[it.ItemID] {
				continue
			}
			if p, ok := cheapest[it.Name]; !ok || it.Price < p {
				cheapest[it.Name] = it.Price
			}
		}
	}
	return cheapest, nil
}

func loadFloors() map[ID]int64 {
	floors := map[ID]int64{}
	if b, err := os.ReadFile(stateFile); err == nil {
		if err := json.Unmarshal(b, &floors); err != nil {
			log.Fatalf("%s: %v", stateFile, err)
		}
	}
	return floors
}

func targetPrice(l Listing, floor int64, other int64, hasOther bool) int64 {
	if !hasOther {
		return l.Price // nobody else sells it: keep the price
	}
	return max(other-toUnits(undercutUSD), floor)
}

func cycle(floors map[ID]int64) error {
	all, err := myListings()
	if err != nil {
		return err
	}
	// Doppler phases share one name but not one price. Raising an escrow listing takes more penalty reserve from your balance.
	var listings []Listing
	for _, l := range all {
		if !l.Escrow && !strings.Contains(l.Name, "Doppler") {
			listings = append(listings, l)
		}
	}
	listed := map[ID]bool{}
	nameSet := map[string]bool{}
	for _, l := range listings {
		listed[l.ItemID] = true
		nameSet[l.Name] = true
	}
	for id := range floors {
		if !listed[id] {
			delete(floors, id)
		}
	}
	for _, l := range listings {
		if _, ok := floors[l.ItemID]; !ok {
			// Rounded up to a whole cent.
			drop := int64(math.Ceil(float64(l.Price)*(1-maxDrop)/10)) * 10
			floors[l.ItemID] = max(drop, toUnits(floorsUSD[l.Name]), 10)
		}
	}
	state, _ := json.MarshalIndent(floors, "", "  ")
	if err := os.WriteFile(stateFile, state, 0o644); err != nil {
		return err
	}
	if len(listings) == 0 {
		log.Print("no listings")
		return nil
	}

	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)
	others, err := cheapestOthers(names, listed)
	if err != nil {
		return err
	}
	type change struct {
		ItemID ID    `json:"item_id"`
		Price  int64 `json:"price"`
	}
	var changes []change
	for _, l := range listings {
		other, hasOther := others[l.Name]
		target := targetPrice(l, floors[l.ItemID], other, hasOther)
		if target == l.Price {
			continue
		}
		log.Printf("%s: %s -> %s (cheapest other %s, floor %s)", l.Name, usd(l.Price), usd(target), usd(other), usd(floors[l.ItemID]))
		changes = append(changes, change{l.ItemID, target})
	}
	if dryRun || len(changes) == 0 {
		return nil
	}

	for i := 0; i < len(changes); i += 50 {
		var res struct {
			Updated []json.RawMessage `json:"updated"`
			Failed  []struct {
				ItemID       ID      `json:"item_id"`
				Msg          string  `json:"msg"`
				MsBeforeNext float64 `json:"msBeforeNext"`
			} `json:"failed"`
		}
		body := map[string]any{"items": changes[i:min(i+50, len(changes))]}
		if err := api("POST", "/v1/edit-items", url.Values{"game": {game}}, body, &res); err != nil {
			return err
		}
		for _, f := range res.Failed {
			// "item not found": sold, in a trade, or paused while you are offline.
			wait := ""
			if f.MsBeforeNext > 0 {
				wait = fmt.Sprintf(" (retry in %.0f s)", math.Ceil(f.MsBeforeNext/1000))
			}
			log.Printf("not changed %s: %s%s", f.ItemID, f.Msg, wait)
		}
		log.Printf("changed %d prices", len(res.Updated))
	}
	return nil
}

func main() {
	if apiKey == "" {
		log.Fatal("Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)")
	}
	log.Printf("dry run: %v", dryRun)
	floors := loadFloors()
	for {
		if err := cycle(floors); err != nil {
			log.Printf("cycle failed: %v", err)
		}
		time.Sleep(checkEverySec * time.Second)
	}
}
