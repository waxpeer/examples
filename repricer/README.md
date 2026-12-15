# CS2 repricer for your Waxpeer listings

A bot that keeps each of your listings one cent under the cheapest other listing of the same item, and never lets a price fall below its floor. In Python, Node.js and Go; all three work the same way. Dry run by default: it logs the price changes it would make and changes nothing until you set `DRY_RUN=0`.

1. Read your listings with [`GET /v1/list-items-steam`](https://docs.waxpeer.com/api/sell-items/list-items-steam).
2. Find the cheapest listing of each name that is not yours with [`GET /v1/search-items-by-name`](https://docs.waxpeer.com/api/buy-items/search-items-by-name), 50 names per request.
3. Aim one cent below it, but never below the floor: 10% under the price the listing had when the bot first saw it, or a price you set per item name. If nobody else sells the item, keep the price. If yours is already the cheapest, the bot raises it to one cent under the next one.
4. Change the prices with [`POST /v1/edit-items`](https://docs.waxpeer.com/api/sell-items/edit-items), 50 per request, every 150 seconds.

The step-by-step walkthrough is the guide [CS2 repricer for your listings](https://docs.waxpeer.com/repricer).

## Run

Get your API key at [waxpeer.com → Profile → Security](https://waxpeer.com/profile/user?tab=security). List the items yourself first, on waxpeer.com or with [`POST /v1/list-items-steam`](https://docs.waxpeer.com/api/sell-items/list-items-steam-post): the bot only changes prices.

```bash
# Python 3.10+
cd python
pip install -r requirements.txt
WAXPEER_API_KEY=... python repricer.py

# Node.js 20+, no dependencies
cd node
WAXPEER_API_KEY=... node repricer.mjs

# Go 1.22+, no dependencies
cd go
WAXPEER_API_KEY=... go run .
```

When the log shows the changes you want, run it again with `DRY_RUN=0`.

## Settings

At the top of the file (in Go: `undercutUSD`, `maxDrop`, `floorsUSD`, `checkEverySec`):

| Setting | Default | Meaning |
|---|---|---|
| `UNDERCUT_USD` | `0.01` | How far under the cheapest other listing to go |
| `MAX_DROP` | `0.10` | The floor is this far under the price a listing had when the bot first saw it |
| `FLOORS_USD` | empty | A floor in USD by item name; the higher of the two floors wins |
| `CHECK_EVERY_SEC` | `150` | How often to check |

The floors are kept in `repricer-state.json` in the folder you run the bot from, so a restart does not lower them. A listing you remove leaves the file; list it again and it gets a new floor from its new price. To change a floor, edit the file.

The bot compares listings by name only. A low float or valuable stickers do not count, so set `FLOORS_USD` for items like that. Doppler knives are skipped (every phase has the same name and a different price), and so are escrow listings, where a higher price takes more penalty reserve from your balance.

## Selling needs more than prices

A listing is only shown while you are online, and every sale has to be sent through Steam. Read [Going online](https://docs.waxpeer.com/authentication#going-online) before you run any selling bot: your account has to send a Steam access token to [`POST /v1/user/steam-token`](https://docs.waxpeer.com/api/user/steam-token) every hour, and a sale you do not send in time is cancelled. The bot does not do either: run it next to the Waxpeer website, extension or app, or next to your own trade bot.
