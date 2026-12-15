// Waxpeer CS2 deal alerts: watch new listings and price drops, send the matching ones to Telegram or Discord.
//
//	go run .                                           # prints alerts
//	TELEGRAM_BOT_TOKEN=... TELEGRAM_CHAT_ID=... go run .
//	DISCORD_WEBHOOK_URL=... go run .
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zishang520/socket.io/clients/engine/v3/transports"
	"github.com/zishang520/socket.io/clients/socket/v3"
	"github.com/zishang520/socket.io/v3/pkg/types"
)

const (
	apiURL  = "https://api.waxpeer.com"
	siteURL = "https://waxpeer.com"
	game    = "csgo"

	pricesRefreshSec = 120
	sendIntervalSec  = 3  // Telegram allows 20 messages a minute in a group
	queueLimit       = 50 // alerts beyond this are dropped, not delayed
)

// Rule: a listing is sent when it matches any rule. Zero fields are not checked; prices in USD.
type Rule struct {
	Label       string
	Name        string
	MinPrice    float64
	MaxPrice    float64
	MaxFloat    float64
	Phase       string
	Sticker     string
	MinDiscount float64
	MinListings int64
}

var rules = []Rule{
	{Label: "Low-float Redline", Name: "AK-47 | Redline (Field-Tested)", MaxFloat: 0.16, MaxPrice: 40},
	{Label: "Kato 14 sticker", Sticker: "Katowice 2014"},
	{Label: "25% below market", MinDiscount: 0.25, MinListings: 20, MinPrice: 5},
}

var (
	telegramAPIURL    = envOr("TELEGRAM_API_URL", "https://api.telegram.org")
	telegramBotToken  = os.Getenv("TELEGRAM_BOT_TOKEN")
	telegramChatID    = os.Getenv("TELEGRAM_CHAT_ID")
	discordWebhookURL = os.Getenv("DISCORD_WEBHOOK_URL")
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func usd(units int64) string { return fmt.Sprintf("$%.2f", float64(units)/1000) }

func toUnits(dollars float64) int64 { return int64(math.Round(dollars * 1000)) }

var nonSlug = regexp.MustCompile(`[^a-zA-Z0-9]+`)

func slug(name string) string {
	return strings.ToLower(strings.Trim(nonSlug.ReplaceAllString(name, "-"), "-"))
}

func contains(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }

// ID accepts an id sent either as a JSON string or as a number.
type ID string

func (id *ID) UnmarshalJSON(b []byte) error {
	*id = ID(strings.Trim(string(b), `"`))
	return nil
}

type Listing struct {
	ItemID       ID       `json:"item_id"`
	Name         string   `json:"name"`
	Price        int64    `json:"price"`
	Game         string   `json:"game"`
	Delivery     string   `json:"delivery"`
	Float        float64  `json:"float"`
	Phase        string   `json:"phase"`
	StickerNames []string `json:"sticker_names"`
}

type PriceRow struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
	Min   int64  `json:"min"`
}

type Alerts struct {
	http    *http.Client
	mu      sync.Mutex
	prices  map[string]PriceRow
	alerted map[ID]int64 // item_id -> price of the last alert
	outbox  []string
	dropped int
}

func (a *Alerts) refreshPrices() error {
	res, err := a.http.Get(apiURL + "/v1/prices?game=" + game)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("/v1/prices: HTTP %d", res.StatusCode)
	}
	var data struct {
		Items []PriceRow `json:"items"`
	}
	if err := json.NewDecoder(res.Body).Decode(&data); err != nil {
		return err
	}
	m := make(map[string]PriceRow, len(data.Items))
	for _, row := range data.Items {
		m[row.Name] = row
	}
	a.mu.Lock()
	a.prices = m
	a.mu.Unlock()
	log.Printf("loaded prices for %d names", len(m))
	return nil
}

func (a *Alerts) matches(r Rule, item Listing) bool {
	if r.Name != "" && !contains(item.Name, r.Name) {
		return false
	}
	if r.MaxPrice > 0 && item.Price > toUnits(r.MaxPrice) {
		return false
	}
	if r.MinPrice > 0 && item.Price < toUnits(r.MinPrice) {
		return false
	}
	if r.MaxFloat > 0 && !(item.Float > 0 && item.Float <= r.MaxFloat) {
		return false
	}
	if r.Phase != "" && !contains(item.Phase, r.Phase) {
		return false
	}
	if r.Sticker != "" {
		found := false
		for _, s := range item.StickerNames {
			found = found || contains(s, r.Sticker)
		}
		if !found {
			return false
		}
	}
	if r.MinDiscount > 0 {
		ref, ok := a.prices[item.Name]
		if !ok || ref.Count < max(r.MinListings, 1) || float64(item.Price) > float64(ref.Min)*(1-r.MinDiscount) {
			return false
		}
	}
	return true
}

func (a *Alerts) format(r Rule, item Listing) string {
	price := usd(item.Price)
	if ref, ok := a.prices[item.Name]; ok && ref.Min > item.Price {
		off := math.Round((1 - float64(item.Price)/float64(ref.Min)) * 100)
		price += fmt.Sprintf(", %.0f%% below the cheapest listing (%s)", off, usd(ref.Min))
	}
	var details []string
	if item.Float > 0 {
		details = append(details, fmt.Sprintf("float %.4f", item.Float))
	}
	if item.Phase != "" {
		details = append(details, item.Phase)
	}
	if len(item.StickerNames) > 0 {
		names := make([]string, len(item.StickerNames))
		for i, s := range item.StickerNames {
			names[i] = strings.TrimPrefix(s, "Sticker | ")
		}
		details = append(details, strings.Join(names, ", "))
	}
	details = append(details, "delivery: "+item.Delivery)
	link := fmt.Sprintf("%s/%s/item?id=%s", siteURL, slug(item.Name), item.ItemID)
	return strings.Join([]string{r.Label + ": " + item.Name, price, strings.Join(details, " · "), link}, "\n")
}

func (a *Alerts) onListing(item Listing) {
	// Runs for every feed event, so only cheap checks here.
	if item.Game != game || item.Name == "" || item.Price == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if last, ok := a.alerted[item.ItemID]; ok && item.Price >= last {
		return
	}
	for _, r := range rules {
		if !a.matches(r, item) {
			continue
		}
		a.alerted[item.ItemID] = item.Price
		if len(a.alerted) > 100_000 {
			clear(a.alerted)
		}
		if len(a.outbox) >= queueLimit {
			a.dropped++
			return
		}
		a.outbox = append(a.outbox, a.format(r, item))
		return
	}
}

func (a *Alerts) onRemoved(itemID ID) {
	a.mu.Lock()
	delete(a.alerted, itemID)
	a.mu.Unlock()
}

func (a *Alerts) post(url string, body any) error {
	payload, _ := json.Marshal(body)
	for range 3 {
		res, err := a.http.Post(url, "application/json", bytes.NewReader(payload))
		if err != nil {
			// The error text holds the URL, and the Telegram URL holds the token.
			var ue interface{ Unwrap() error }
			if errors.As(err, &ue) {
				err = ue.Unwrap()
			}
			return err
		}
		var data struct {
			Description string  `json:"description"`
			Message     string  `json:"message"`
			RetryAfter  float64 `json:"retry_after"`
			Parameters  struct {
				RetryAfter float64 `json:"retry_after"`
			} `json:"parameters"`
		}
		_ = json.NewDecoder(res.Body).Decode(&data)
		res.Body.Close()
		if res.StatusCode < 300 {
			return nil
		}
		if res.StatusCode != http.StatusTooManyRequests {
			return fmt.Errorf("HTTP %d: %s%s", res.StatusCode, data.Description, data.Message)
		}
		// Telegram puts the wait in parameters.retry_after, Discord in retry_after.
		wait := max(data.Parameters.RetryAfter, data.RetryAfter)
		if wait == 0 {
			wait = 5
		}
		log.Printf("rate limited, waiting %.1f s", wait)
		time.Sleep(time.Duration(wait * float64(time.Second)))
	}
	return errors.New("still rate limited")
}

func (a *Alerts) send(text string) {
	telegram := telegramBotToken != "" && telegramChatID != ""
	if telegram {
		err := a.post(telegramAPIURL+"/bot"+telegramBotToken+"/sendMessage", map[string]string{"chat_id": telegramChatID, "text": text})
		if err != nil {
			log.Printf("Telegram: %v", err)
		}
	}
	if discordWebhookURL != "" {
		err := a.post(discordWebhookURL, map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}})
		if err != nil {
			log.Printf("Discord: %v", err)
		}
	}
	if !telegram && discordWebhookURL == "" {
		log.Printf("ALERT\n%s", text)
	}
}

func (a *Alerts) sender() {
	for {
		a.mu.Lock()
		var text string
		if len(a.outbox) > 0 {
			text, a.outbox = a.outbox[0], a.outbox[1:]
		}
		dropped := a.dropped
		a.dropped = 0
		a.mu.Unlock()
		if dropped > 0 {
			log.Printf("queue full, dropped %d alerts", dropped)
		}
		if text == "" {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		a.send(text)
		time.Sleep(sendIntervalSec * time.Second)
	}
}

func decode(args []any, out any) bool {
	if len(args) == 0 {
		return false
	}
	raw, err := json.Marshal(args[0])
	return err == nil && json.Unmarshal(raw, out) == nil
}

func main() {
	// The Socket.IO client catches Ctrl-C for its own cleanup, so the bot has to wait for it too or it never exits.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	a := &Alerts{http: &http.Client{Timeout: 30 * time.Second}, alerted: map[ID]int64{}}
	if err := a.refreshPrices(); err != nil {
		log.Fatal(err)
	}
	go func() {
		for range time.Tick(pricesRefreshSec * time.Second) {
			if err := a.refreshPrices(); err != nil {
				log.Printf("prices: %v", err)
			}
		}
	}()
	go a.sender()

	opts := socket.DefaultOptions()
	opts.SetTransports(types.NewSet(transports.WebSocket))
	opts.SetReconnection(true)
	client, err := socket.Connect(siteURL, opts)
	if err != nil {
		log.Fatal(err)
	}
	client.On("connect", func(...any) {
		client.Emit("sub", map[string]string{"name": game})
		log.Printf("watching %s listings, %d rules", game, len(rules))
	})
	onEvent := func(args ...any) {
		var item Listing
		if decode(args, &item) {
			a.onListing(item)
		}
	}
	client.On("new", onEvent)
	client.On("update", onEvent)
	client.On("removed", func(args ...any) {
		var item Listing
		if decode(args, &item) {
			a.onRemoved(item.ItemID)
		}
	})
	<-stop
	client.Disconnect()
}
