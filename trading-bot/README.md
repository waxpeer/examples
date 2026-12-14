# CS2 trading bot

A CS2 skin trading and arbitrage bot on the Waxpeer API, in Python, Node.js and Go. All three versions work the same way:

1. Subscribe to the public [Socket.IO feed](https://docs.waxpeer.com/socketio), which pushes every new listing and price change.
2. Keep the market price of every item name from [`GET /v1/prices`](https://docs.waxpeer.com/api/buy-items/prices), refreshed every two minutes.
3. Flag a listing as a deal when it is at least 15% below the cheapest other listing and the expected profit after the sell fee is at least $1.
4. Recheck it with [`GET /v1/check-availability`](https://docs.waxpeer.com/api/buy-items/check-availability) and buy it with [`GET /v1/buy-one-p2p`](https://docs.waxpeer.com/api/buy-items/buy-one-p2p).
5. Track each purchase with [`GET /v1/check-many-project-id`](https://docs.waxpeer.com/api/buy-items/check-many-project-id) until the item is delivered or the money comes back.

The step-by-step walkthrough is the guide [Build a CS2 trading bot with the Waxpeer API](https://docs.waxpeer.com/trading-bot).

## Before you start

- An API key from [waxpeer.com → Profile → Security](https://waxpeer.com/profile/user?tab=security).
- Your Steam trade link set in your Waxpeer profile: bought items go there.
- Balance on Waxpeer: purchases are paid from it.

## Run

The bot starts in dry-run mode: it logs the deals it would buy and buys nothing.

```bash
# Python 3.10+
cd python
pip install -r requirements.txt
WAXPEER_API_KEY=your_key python trading_bot.py

# Node.js 20+
cd node
npm install
WAXPEER_API_KEY=your_key node trading-bot.mjs

# Go 1.26+
cd go
WAXPEER_API_KEY=your_key go run .
```

`DRY_RUN=0` makes it buy for real, within the limits at the top of the file: at most $100 per item and $300 per day by default.

## Settings

The Go version names them in camelCase (`minDiscount`, `maxPriceUSD`, ...).

| Setting | Default | Meaning |
|---|---|---|
| `MIN_DISCOUNT` | 0.15 | How far below the cheapest other listing a listing must be |
| `MIN_PROFIT_USD` | 1.00 | Expected profit after the sell fee |
| `MIN_LISTINGS` | 20 | Skip item names with fewer listings |
| `MAX_PRICE_USD` | 100 | Most the bot pays for one item |
| `DAILY_BUDGET_USD` | 300 | Most the bot spends per day |

Prices in the API are integers where 1000 = $1. Rate limits and how the script handles them are on the [guide page](https://docs.waxpeer.com/trading-bot#rate-limits).
