# CS2 prices and inventory value

A script that exports the price of every CS2 item on Waxpeer to a CSV file, or tells you what a Steam inventory is worth at Waxpeer prices. In Python, Node.js and Go; all three work the same way and write the same files. No API key and no Waxpeer account needed.

1. Read the lowest price and the number of listings of every item name with [`GET /v1/prices`](https://docs.waxpeer.com/api/buy-items/prices), one request for the whole game. Prices are in thousandths of a dollar: `1000` is $1.
2. With no arguments, write them all to `prices.csv`.
3. With a SteamID64, read that account's public inventory from Steam, count the items by name, price each one at the lowest Waxpeer listing and write `inventory.csv`, most valuable first.

The step-by-step walkthrough is the guide [CS2 prices and inventory value](https://docs.waxpeer.com/prices).

## Run

```bash
# Python 3.10+
cd python
pip install -r requirements.txt
python prices.py                     # every CS2 price -> prices.csv
python prices.py 76561198000000000   # that inventory -> inventory.csv

# Node.js 20+, no dependencies
cd node
node prices.mjs
node prices.mjs 76561198000000000

# Go 1.22+, no dependencies
cd go
go run .
go run . 76561198000000000
```

Set `GAME=dota2`, `tf2` or `rust` for another game (default `csgo`, which is CS2).

The inventory has to be public: Steam → Edit Profile → Privacy Settings → Inventory → Public. The 17-digit SteamID64 is in your profile URL, unless you set a custom one, and on the [Steam account details](https://store.steampowered.com/account/) page.

## What the numbers mean

| Column | Meaning |
|---|---|
| `waxpeer_min_usd` | The cheapest listing of that name on Waxpeer right now: what a buyer pays, and the price you would have to beat to sell first. You get it minus the sale fee. |
| `waxpeer_listings` | How many listings of that name there are. A low count means a thin market and a price that can jump. |
| `steam_usd` | Waxpeer's reference Steam price for the name, mostly the Steam Market average. |
| `value_usd`, `steam_value_usd` | The price times how many of the item you have. |

Prices are by name only. A low float, a Doppler phase or valuable stickers are not priced: those items are worth more than the line says. Items with no Waxpeer listing at all are at the bottom of `inventory.csv` with no price.

Steam's public inventory hides CS2 items that are still trade-locked after a trade, and the script skips items that can never be sold, such as medals and service coins. So the total is what you can sell now, not everything you own.

Steam limits its inventory endpoint per IP. On a `429` the script waits and retries three times, then stops: wait a few minutes and run it again.
