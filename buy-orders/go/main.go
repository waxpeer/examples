// Waxpeer CS2 buy-order bot: keeps one buy order per item one price step above the best other order, within your price range.
//
//	WAXPEER_API_KEY=... go run .            # dry run: logs what it would place or change, changes nothing
//	WAXPEER_API_KEY=... DRY_RUN=0 go run .  # places and changes orders for real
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
	"strconv"
	"time"
)

const (
	game          = "csgo"
	checkEverySec = 60
	stateFile     = "buy-orders-state.json" // the order the bot placed for each item
)

// Target is one order per item. MinPrice: where to start when nobody else bids. MaxPrice: never bid above it. Prices in USD.
type Target struct {
	Name     string
	MinPrice float64
	MaxPrice float64
	Amount   int
}

var targets = []Target{
	{Name: "Spectrum 2 Case", MinPrice: 1.80, MaxPrice: 2.10, Amount: 5},
	{Name: "AK-47 | Slate (Field-Tested)", MinPrice: 3.00, MaxPrice: 3.50, Amount: 2},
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

type Order struct {
	ID      int64           `json:"id"`
	Name    string          `json:"name"`
	Price   int64           `json:"price"`
	Amount  int             `json:"amount"`
	Filled  int             `json:"filled"`
	Filters json.RawMessage `json:"filters"`
}

func (o Order) filtered() bool { return len(o.Filters) > 0 && string(o.Filters) != "null" }

type reply struct {
	Success bool   `json:"success"`
	Msg     string `json:"msg"`
	Code    string `json:"code"`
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

// step is what an order price must be a multiple of.
func step(price int64) int64 {
	switch {
	case price < 5000:
		return 10
	case price < 10000:
		return 50
	case price < 100000:
		return 100
	case price < 500000:
		return 1000
	case price < 1000000:
		return 5000
	}
	return 10000
}

func roundDown(price int64) int64 { return price - price%step(price) }

func targetPrice(t Target, bestOther int64, hasOther bool) int64 {
	low := toUnits(t.MinPrice)
	high := roundDown(toUnits(t.MaxPrice))
	wanted := low
	if hasOther {
		wanted = bestOther + step(bestOther)
	}
	return min(roundDown(max(wanted, low)), high)
}

func myOrders() ([]Order, error) {
	var orders []Order
	for skip := 0; ; skip += 100 {
		var data struct {
			reply
			Orders []Order `json:"orders"`
		}
		params := url.Values{"own": {"1"}, "game": {game}, "skip": {strconv.Itoa(skip)}}
		if err := api("GET", "/v2/buy-orders", params, nil, &data); err != nil {
			return nil, err
		}
		if !data.Success {
			return nil, fmt.Errorf("/v2/buy-orders: %s", data.Msg)
		}
		orders = append(orders, data.Orders...)
		if len(data.Orders) < 100 {
			return orders, nil
		}
	}
}

// bestOtherOrder is the highest order of this item that is not yours. Orders with filters buy only some copies, so they are left out.
func bestOtherOrder(name string, mine map[int64]Order) (int64, bool, error) {
	var data struct {
		reply
		Orders []Order `json:"orders"`
	}
	if err := api("GET", "/v2/buy-orders", url.Values{"name": {name}, "game": {game}}, nil, &data); err != nil {
		return 0, false, err
	}
	if !data.Success {
		return 0, false, fmt.Errorf("/v2/buy-orders: %s", data.Msg)
	}
	for _, o := range data.Orders {
		if _, own := mine[o.ID]; !own && !o.filtered() {
			return o.Price, true, nil
		}
	}
	return 0, false, nil
}

func whyClosed(orderID int64) string {
	var data struct {
		History []struct {
			OrderID *int64  `json:"order_id"`
			Kind    string  `json:"kind"`
			Reason  *string `json:"reason"`
		} `json:"history"`
	}
	if err := api("GET", "/v2/buy-order-history", url.Values{"game": {game}, "limit": {"100"}}, nil, &data); err != nil {
		return "closed"
	}
	filled, seen, cancel := 0, false, ""
	for _, e := range data.History {
		if e.OrderID == nil || *e.OrderID != orderID {
			continue
		}
		seen = true
		if e.Kind == "filled" {
			filled++
		} else if e.Reason != nil {
			cancel = *e.Reason
		}
	}
	if !seen {
		return "closed"
	}
	if cancel != "" {
		return fmt.Sprintf("%d bought, cancelled: %s", filled, cancel)
	}
	return fmt.Sprintf("%d bought", filled)
}

type placed struct {
	ID   int64 `json:"id"`
	Done bool  `json:"done,omitempty"`
}

func loadState() map[string]placed {
	state := map[string]placed{}
	if b, err := os.ReadFile(stateFile); err == nil {
		if err := json.Unmarshal(b, &state); err != nil {
			log.Fatalf("%s: %v", stateFile, err)
		}
	}
	return state
}

func cycle(state map[string]placed) error {
	orders, err := myOrders()
	if err != nil {
		return err
	}
	byID := map[int64]Order{}
	for _, o := range orders {
		byID[o.ID] = o
	}

	for _, t := range targets {
		p, hasPlaced := state[t.Name]
		if p.Done {
			continue
		}
		order, open := byID[p.ID]
		if hasPlaced && !open {
			// Filled, cancelled for lack of balance, or removed by hand: the bot does not place it again.
			log.Printf("%s: order %d is closed (%s)", t.Name, p.ID, whyClosed(p.ID))
			state[t.Name] = placed{ID: p.ID, Done: true}
			continue
		}
		if !open {
			// An order you placed by hand for this item is taken over.
			for _, o := range orders {
				if o.Name == t.Name && !o.filtered() {
					order, open = o, true
					break
				}
			}
		}

		bestOther, hasOther, err := bestOtherOrder(t.Name, byID)
		if err != nil {
			return err
		}
		price := targetPrice(t, bestOther, hasOther)
		other := "none"
		if hasOther {
			other = usd(bestOther)
		}
		why := fmt.Sprintf("best other order %s, range %s-%s", other, usd(toUnits(t.MinPrice)), usd(toUnits(t.MaxPrice)))

		switch {
		case !open:
			log.Printf("%s: place %d at %s (%s)", t.Name, t.Amount, usd(price), why)
			if dryRun {
				continue
			}
			var res struct {
				reply
				Order Order `json:"order"`
			}
			body := map[string]any{"name": t.Name, "game": game, "price": price, "amount": t.Amount}
			if err := api("POST", "/v2/create-buy-order", url.Values{}, body, &res); err != nil {
				return err
			}
			if !res.Success {
				log.Printf("%s: not placed: %s %s", t.Name, res.Code, res.Msg)
				continue
			}
			state[t.Name] = placed{ID: res.Order.ID}
		case order.Price != price:
			log.Printf("%s: %s -> %s, %d/%d bought (%s)", t.Name, usd(order.Price), usd(price), order.Filled, order.Amount, why)
			state[t.Name] = placed{ID: order.ID}
			if dryRun {
				continue
			}
			var res reply
			body := map[string]any{"id": order.ID, "price": price, "amount": order.Amount}
			if err := api("POST", "/v2/edit-buy-order", url.Values{}, body, &res); err != nil {
				return err
			}
			if !res.Success {
				log.Printf("%s: not changed: %s %s", t.Name, res.Code, res.Msg)
			}
		default:
			state[t.Name] = placed{ID: order.ID}
		}
	}
	b, _ := json.MarshalIndent(state, "", "  ")
	return os.WriteFile(stateFile, b, 0o644)
}

func main() {
	if apiKey == "" {
		log.Fatal("Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)")
	}
	log.Printf("dry run: %v", dryRun)
	state := loadState()
	for {
		if err := cycle(state); err != nil {
			log.Printf("cycle failed: %v", err)
		}
		time.Sleep(checkEverySec * time.Second)
	}
}
