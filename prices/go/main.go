// Waxpeer prices: export every item's price to CSV, or value a Steam inventory at Waxpeer and Steam prices.
//
//	go run .                     # all CS2 prices -> prices.csv
//	go run . 76561198000000000   # that account's CS2 inventory -> inventory.csv
//	GAME=rust go run . ...       # csgo (default), dota2, tf2 or rust
package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"time"
)

var (
	apiURL   = envOr("WAXPEER_API_URL", "https://api.waxpeer.com")
	game     = envOr("GAME", "csgo")
	steamApp = map[string]int{"csgo": 730, "dota2": 570, "tf2": 440, "rust": 252490}
	client   = &http.Client{Timeout: 60 * time.Second}
)

type Price struct {
	Name       string `json:"name"`
	Min        int64  `json:"min"`
	Count      int64  `json:"count"`
	SteamPrice int64  `json:"steam_price"`
}

type Row struct {
	Name     string
	Qty      int64
	Price    Price
	Value    int64
	SteamVal int64
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func usd(units int64) string {
	return fmt.Sprintf("%.3f", float64(units)/1000)
}

func getJSON(u string, out any) (int, error) {
	res, err := client.Get(u)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, nil
	}
	return res.StatusCode, json.NewDecoder(res.Body).Decode(out)
}

// waxpeerPrices returns every item with at least one listing on Waxpeer. No API key needed.
func waxpeerPrices() (map[string]Price, error) {
	var body struct {
		Items []Price `json:"items"`
	}
	status, err := getJSON(apiURL+"/v1/prices?game="+url.QueryEscape(game), &body)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("/v1/prices: HTTP %d", status)
	}
	prices := make(map[string]Price, len(body.Items))
	for _, p := range body.Items {
		prices[p.Name] = p
	}
	return prices, nil
}

// steamInventory counts the account's marketable items by name, from Steam's public inventory.
func steamInventory(steamID string) (map[string]int64, error) {
	q := url.Values{"l": {"english"}, "count": {"2000"}}
	counts := map[string]int64{}
	for {
		var page struct {
			Assets []struct {
				ClassID    string `json:"classid"`
				InstanceID string `json:"instanceid"`
				Amount     string `json:"amount"`
			} `json:"assets"`
			Descriptions []struct {
				ClassID        string `json:"classid"`
				InstanceID     string `json:"instanceid"`
				MarketHashName string `json:"market_hash_name"`
				Marketable     int    `json:"marketable"`
			} `json:"descriptions"`
			MoreItems   int    `json:"more_items"`
			LastAssetID string `json:"last_assetid"`
		}
		u := fmt.Sprintf("https://steamcommunity.com/inventory/%s/%d/2?%s", url.PathEscape(steamID), steamApp[game], q.Encode())
		var status int
		var err error
		for _, wait := range []int{15, 30, 60, 0} { // Steam limits this endpoint per IP and answers 429 in bursts
			if status, err = getJSON(u, &page); err != nil || status != http.StatusTooManyRequests || wait == 0 {
				break
			}
			log.Printf("Steam rate limit, retrying in %d s", wait)
			time.Sleep(time.Duration(wait) * time.Second)
		}
		switch {
		case err != nil:
			return nil, err
		case status == http.StatusForbidden:
			return nil, errors.New("Steam says the inventory is private: set it to public in the Steam privacy settings")
		case status == http.StatusUnauthorized:
			return nil, errors.New("Steam has no inventory for this game on that account: it has no items in it")
		case status == http.StatusTooManyRequests:
			return nil, errors.New("Steam rate limit: try again in a few minutes")
		case status != http.StatusOK:
			return nil, fmt.Errorf("Steam inventory: HTTP %d", status)
		}
		names := map[string]string{}
		for _, d := range page.Descriptions {
			if d.Marketable == 1 {
				names[d.ClassID+"_"+d.InstanceID] = d.MarketHashName
			}
		}
		for _, a := range page.Assets {
			if name, ok := names[a.ClassID+"_"+a.InstanceID]; ok {
				n, err := strconv.ParseInt(a.Amount, 10, 64)
				if err != nil || n < 1 {
					n = 1
				}
				counts[name] += n
			}
		}
		if page.MoreItems == 0 {
			return counts, nil
		}
		q.Set("start_assetid", page.LastAssetID)
		time.Sleep(2 * time.Second)
	}
}

func writeCSV(path string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.WriteAll(rows); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func exportPrices(prices map[string]Price) error {
	names := make([]string, 0, len(prices))
	for name := range prices {
		names = append(names, name)
	}
	sort.Strings(names)
	rows := [][]string{{"name", "waxpeer_min_usd", "waxpeer_listings", "steam_usd"}}
	for _, name := range names {
		p := prices[name]
		rows = append(rows, []string{name, usd(p.Min), strconv.FormatInt(p.Count, 10), steamUSD(p.SteamPrice)})
	}
	if err := writeCSV("prices.csv", rows); err != nil {
		return err
	}
	fmt.Printf("wrote %d %s prices to prices.csv\n", len(prices), game)
	return nil
}

func steamUSD(units int64) string {
	if units == 0 {
		return ""
	}
	return usd(units)
}

func valueInventory(steamID string, prices map[string]Price) error {
	counts, err := steamInventory(steamID)
	if err != nil {
		return err
	}
	var rows []Row
	var unpriced []string
	var items int64
	for name, qty := range counts {
		items += qty
		p, ok := prices[name]
		if !ok { // nobody lists it on Waxpeer right now
			unpriced = append(unpriced, name)
			continue
		}
		rows = append(rows, Row{Name: name, Qty: qty, Price: p, Value: p.Min * qty, SteamVal: p.SteamPrice * qty})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Value != rows[j].Value {
			return rows[i].Value > rows[j].Value
		}
		return rows[i].Name < rows[j].Name
	})
	sort.Strings(unpriced)

	out := [][]string{{"name", "qty", "waxpeer_min_usd", "waxpeer_listings", "steam_usd", "value_usd", "steam_value_usd"}}
	var total, steamTotal int64
	for _, r := range rows {
		total += r.Value
		steamTotal += r.SteamVal
		out = append(out, []string{r.Name, strconv.FormatInt(r.Qty, 10), usd(r.Price.Min), strconv.FormatInt(r.Price.Count, 10),
			steamUSD(r.Price.SteamPrice), usd(r.Value), steamUSD(r.SteamVal)})
	}
	for _, name := range unpriced {
		out = append(out, []string{name, strconv.FormatInt(counts[name], 10), "", "0", "", "", ""})
	}
	if err := writeCSV("inventory.csv", out); err != nil {
		return err
	}

	for i, r := range rows {
		if i == 10 {
			break
		}
		name := []rune(r.Name)
		if len(name) > 60 {
			name = name[:60]
		}
		fmt.Printf("%4d x %-60s %10s\n", r.Qty, string(name), usd(r.Value))
	}
	fmt.Printf("%d marketable items, %d names with no Waxpeer listing\n", items, len(unpriced))
	fmt.Printf("value at the lowest Waxpeer price: $%s (Steam: $%s), full list in inventory.csv\n", usd(total), usd(steamTotal))
	return nil
}

func main() {
	log.SetFlags(0)
	if _, ok := steamApp[game]; !ok {
		log.Fatal("GAME must be one of csgo, dota2, tf2, rust")
	}
	var steamID string
	if len(os.Args) > 1 {
		steamID = os.Args[1]
		if !regexp.MustCompile(`^\d{17}$`).MatchString(steamID) {
			log.Fatal("pass the 17-digit SteamID64, e.g. 76561198000000000")
		}
	}
	prices, err := waxpeerPrices()
	if err != nil {
		log.Fatal(err)
	}
	if steamID != "" {
		err = valueInventory(steamID, prices)
	} else {
		err = exportPrices(prices)
	}
	if err != nil {
		log.Fatal(err)
	}
}
