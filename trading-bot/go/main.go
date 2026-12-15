// Waxpeer CS2 trading bot: watch new listings, buy the ones priced well below the market.
//
//	WAXPEER_API_KEY=... go run .            # dry run: logs deals, buys nothing
//	WAXPEER_API_KEY=... DRY_RUN=0 go run .  # buys for real
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zishang520/socket.io/clients/engine/v3/transports"
	"github.com/zishang520/socket.io/clients/socket/v3"
	"github.com/zishang520/socket.io/v3/pkg/types"
)

const (
	game             = "csgo"
	minDiscount      = 0.15   // listing must be at least 15% below the cheapest other listing
	minProfitUSD     = 1.00   // expected profit after the sell fee
	minListings      = 20     // skip illiquid names
	maxPriceUSD      = 100.00 // most the bot pays for one item
	dailyBudgetUSD   = 300.00 // most the bot spends per day
	pricesRefreshSec = 120
)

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
	ItemID   ID     `json:"item_id"`
	Name     string `json:"name"`
	Price    int64  `json:"price"`
	Game     string `json:"game"`
	Delivery string `json:"delivery"`
}

type PriceRow struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
	Min   int64  `json:"min"`
}

type User struct {
	Tradelink string          `json:"tradelink"`
	Wallet    int64           `json:"wallet"`
	SellFees  json.RawMessage `json:"sell_fees"`
}

type Availability struct {
	ItemID   ID     `json:"item_id"`
	Price    int64  `json:"price"`
	Selling  bool   `json:"selling"`
	UnlockAt any    `json:"unlock_at"`
	Name     string `json:"name"`
}

type BuyResult struct {
	Success bool   `json:"success"`
	Msg     string `json:"msg"`
	ID      ID     `json:"id"`
	Price   int64  `json:"price"`
}

type Trade struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	Done      bool   `json:"done"`
	Status    int    `json:"status"`
	TradeID   any    `json:"trade_id"`
	Reason    string `json:"reason"`
}

type Waxpeer struct {
	key  string
	http *http.Client
}

func (w *Waxpeer) get(path string, params url.Values, out any) error {
	if params == nil {
		params = url.Values{}
	}
	if w.key != "" {
		params.Set("api", w.key)
	}
	u := apiURL + path + "?" + params.Encode()
	for range 5 {
		res, err := w.http.Get(u)
		if err != nil {
			return err
		}
		if res.StatusCode == http.StatusTooManyRequests {
			res.Body.Close()
			wait, _ := strconv.ParseFloat(res.Header.Get("Retry-After"), 64)
			if wait <= 0 {
				wait = 5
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

func (w *Waxpeer) User() (User, error) {
	var data struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
		User    User   `json:"user"`
	}
	if err := w.get("/v1/user", nil, &data); err != nil {
		return User{}, err
	}
	if !data.Success {
		return User{}, fmt.Errorf("/v1/user: %s", data.Msg)
	}
	return data.User, nil
}

func (w *Waxpeer) Prices() (map[string]PriceRow, error) {
	var data struct {
		Items []PriceRow `json:"items"`
	}
	if err := w.get("/v1/prices", url.Values{"game": {game}}, &data); err != nil {
		return nil, err
	}
	m := make(map[string]PriceRow, len(data.Items))
	for _, row := range data.Items {
		m[row.Name] = row
	}
	return m, nil
}

func (w *Waxpeer) CheckAvailability(itemID string) (*Availability, error) {
	var data struct {
		Items []Availability `json:"items"`
	}
	if err := w.get("/v1/check-availability", url.Values{"item_id": {itemID}}, &data); err != nil {
		return nil, err
	}
	for _, row := range data.Items {
		if string(row.ItemID) == itemID {
			return &row, nil
		}
	}
	return nil, nil
}

func (w *Waxpeer) Buy(itemID string, price int64, partner, token, projectID string) (BuyResult, error) {
	params := url.Values{
		"item_id": {itemID}, "price": {strconv.FormatInt(price, 10)},
		"partner": {partner}, "token": {token}, "project_id": {projectID},
	}
	var res BuyResult
	err := w.get("/v1/buy-one-p2p", params, &res)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		// Same project_id: if the first request went through, this one is refused and charges nothing.
		res = BuyResult{}
		err = w.get("/v1/buy-one-p2p", params, &res)
	}
	return res, err
}

func (w *Waxpeer) Trades(projectIDs []string) ([]Trade, error) {
	var rows []Trade
	for i := 0; i < len(projectIDs); i += 100 {
		var data struct {
			Trades []Trade `json:"trades"`
		}
		if err := w.get("/v1/check-many-project-id", url.Values{"id": projectIDs[i:min(i+100, len(projectIDs))]}, &data); err != nil {
			return nil, err
		}
		rows = append(rows, data.Trades...)
	}
	return rows, nil
}

type Bot struct {
	api        *Waxpeer
	prices     atomic.Pointer[map[string]PriceRow] // read by the feed goroutine, replaced by the worker
	pricesAt   time.Time
	candidates chan Listing
	pending    map[string]string
	spentToday int64
	day        string
	partner    string
	token      string
	sellFee    float64
}

func NewBot(api *Waxpeer) (*Bot, error) {
	me, err := api.User()
	if err != nil {
		return nil, err
	}
	link, _ := url.Parse(me.Tradelink)
	q := link.Query()
	if q.Get("partner") == "" || q.Get("token") == "" {
		return nil, errors.New("set your Steam trade link on waxpeer.com first")
	}
	fee, err := strconv.ParseFloat(strings.Trim(string(me.SellFees), `"`), 64)
	if err != nil || fee == 0 {
		fee = 0.95
	}
	log.Printf("balance %s, dry_run=%v", usd(me.Wallet), dryRun)
	return &Bot{
		api: api, candidates: make(chan Listing, 1000), pending: map[string]string{},
		day: time.Now().Format(time.DateOnly), partner: q.Get("partner"), token: q.Get("token"), sellFee: fee,
	}, nil
}

func (b *Bot) refreshPrices() error {
	if time.Since(b.pricesAt) < pricesRefreshSec*time.Second {
		return nil
	}
	m, err := b.api.Prices()
	if err != nil {
		return err
	}
	b.prices.Store(&m)
	b.pricesAt = time.Now()
	log.Printf("loaded prices for %d names", len(m))
	return nil
}

func (b *Bot) isDeal(item Listing) (market, profit int64, ok bool) {
	// "hold" listings are still under a Steam trade lock, "manual" ones take up to 12 hours.
	if item.Game != game || (item.Delivery != "instant" && item.Delivery != "regular") {
		return 0, 0, false
	}
	prices := b.prices.Load()
	if prices == nil {
		return 0, 0, false
	}
	ref, found := (*prices)[item.Name]
	if !found || ref.Count < minListings || item.Price > toUnits(maxPriceUSD) {
		return 0, 0, false
	}
	market = ref.Min // cheapest listing at the last refresh; swap in another market's price here
	if float64(item.Price) > float64(market)*(1-minDiscount) {
		return 0, 0, false
	}
	profit = int64(float64(market)*b.sellFee) - item.Price
	if profit < toUnits(minProfitUSD) {
		return 0, 0, false
	}
	return market, profit, true
}

func (b *Bot) onListing(item Listing) {
	// Runs for every feed event, so only cheap checks here.
	if _, _, ok := b.isDeal(item); ok {
		select {
		case b.candidates <- item:
		default:
		}
	}
}

func (b *Bot) tryBuy(item Listing) error {
	market, profit, ok := b.isDeal(item)
	if !ok {
		return nil
	}
	itemID, price := string(item.ItemID), item.Price
	if today := time.Now().Format(time.DateOnly); today != b.day {
		b.day, b.spentToday = today, 0
	}
	if b.spentToday+price > toUnits(dailyBudgetUSD) {
		log.Printf("daily budget reached, skip %s", item.Name)
		return nil
	}

	live, err := b.api.CheckAvailability(itemID)
	if err != nil {
		return err
	}
	if live == nil || !live.Selling || (live.UnlockAt != nil && live.UnlockAt != "") || live.Price > price {
		return nil
	}
	log.Printf("DEAL %s for %s (market %s, expected profit %s)", item.Name, usd(price), usd(market), usd(profit))
	if dryRun {
		return nil
	}

	// Count the money and remember the project_id before calling: if the call dies on a
	// timeout, the purchase may still have gone through, and tracking will find it.
	projectID := "bot-" + randomHex(12)
	b.spentToday += price
	b.pending[projectID] = item.Name
	res, err := b.api.Buy(itemID, price, b.partner, b.token, projectID)
	if err != nil {
		return err
	}
	if res.Success {
		paid := res.Price
		if paid == 0 {
			paid = price
		}
		log.Printf("bought %s for %s, purchase id %v", item.Name, usd(paid), res.ID)
	} else if !strings.Contains(res.Msg, "already exists") {
		b.spentToday -= price
		delete(b.pending, projectID)
		log.Printf("not bought %s: %s", item.Name, res.Msg)
	}
	return nil
}

func (b *Bot) trackTrades() error {
	if len(b.pending) == 0 {
		return nil
	}
	ids := make([]string, 0, len(b.pending))
	for id := range b.pending {
		ids = append(ids, id)
	}
	trades, err := b.api.Trades(ids)
	if err != nil {
		return err
	}
	for _, t := range trades {
		if !t.Done {
			continue
		}
		name, found := b.pending[t.ProjectID]
		if !found {
			name = t.Name
		}
		delete(b.pending, t.ProjectID)
		if t.Status == 5 {
			log.Printf("completed: %s (Steam trade %v)", name, t.TradeID)
		} else {
			log.Printf("cancelled: %s (%s)", name, t.Reason)
		}
	}
	return nil
}

func (b *Bot) worker() {
	var lastTrack time.Time
	for {
		err := b.refreshPrices()
		if err == nil && time.Since(lastTrack) > 30*time.Second {
			err = b.trackTrades()
			lastTrack = time.Now()
		}
		if err == nil {
			select {
			case item := <-b.candidates:
				err = b.tryBuy(item)
			case <-time.After(time.Second):
			}
		}
		if err != nil {
			log.Printf("worker error: %v", err)
			time.Sleep(5 * time.Second)
		}
	}
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func decodeListing(args []any) (Listing, bool) {
	if len(args) == 0 {
		return Listing{}, false
	}
	raw, err := json.Marshal(args[0])
	if err != nil {
		return Listing{}, false
	}
	var item Listing
	return item, json.Unmarshal(raw, &item) == nil
}

func main() {
	// The Socket.IO client catches Ctrl-C for its own cleanup, so the bot has to wait for it too or it never exits.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	log.SetFlags(log.LstdFlags)
	if apiKey == "" {
		log.Fatal("Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)")
	}
	bot, err := NewBot(&Waxpeer{key: apiKey, http: &http.Client{Timeout: 20 * time.Second}})
	if err != nil {
		log.Fatal(err)
	}
	if err := bot.refreshPrices(); err != nil {
		log.Fatal(err)
	}
	go bot.worker()

	opts := socket.DefaultOptions()
	opts.SetTransports(types.NewSet(transports.WebSocket))
	opts.SetReconnection(true)
	client, err := socket.Connect("https://waxpeer.com", opts)
	if err != nil {
		log.Fatal(err)
	}
	client.On("connect", func(...any) {
		client.Emit("sub", map[string]string{"name": game})
		log.Printf("listening for new %s listings", game)
	})
	onEvent := func(args ...any) {
		if item, ok := decodeListing(args); ok {
			bot.onListing(item)
		}
	}
	client.On("new", onEvent)
	client.On("update", onEvent) // price drops arrive as updates
	<-stop
	client.Disconnect()
}
