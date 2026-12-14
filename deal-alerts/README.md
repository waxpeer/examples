# CS2 deal alerts for Telegram and Discord

A bot that watches every new Waxpeer listing and price drop and sends the ones you care about to a Telegram chat or a Discord channel: a low-float skin under your price, a Katowice 2014 sticker, anything 25% below the cheapest listing. In Python, Node.js and Go; all three work the same way and need no Waxpeer account or API key.

1. Subscribe to the public [Socket.IO feed](https://docs.waxpeer.com/socketio), which pushes every new listing and price change.
2. Keep the cheapest price of every item name from [`GET /v1/prices`](https://docs.waxpeer.com/api/buy-items/prices), refreshed every two minutes.
3. Match each listing against your rules: name, price, float, Doppler phase, sticker, discount to the market.
4. Send a message with the price, float, stickers and a link to the listing, at most one every 3 seconds, and never twice for the same listing unless its price drops.

The step-by-step walkthrough is the guide [CS2 deal alerts for Telegram and Discord](https://docs.waxpeer.com/deal-alerts).

## Run

With no Telegram or Discord settings the bot prints alerts to the console.

```bash
# Python 3.10+
cd python
pip install -r requirements.txt
python deal_alerts.py

# Node.js 20+
cd node
npm install
node deal-alerts.mjs

# Go 1.26+
cd go
go run .
```

To send alerts, set either or both:

| Variable | Where to get it |
|---|---|
| `TELEGRAM_BOT_TOKEN` | Create a bot with [@BotFather](https://t.me/BotFather). |
| `TELEGRAM_CHAT_ID` | Your chat, group or channel id. Send the bot a message, then open `https://api.telegram.org/bot<token>/getUpdates` and read `chat.id`. In a channel, add the bot as an admin. |
| `DISCORD_WEBHOOK_URL` | Channel settings → Integrations → Webhooks → New Webhook → Copy Webhook URL. |

The bot token and the webhook URL are secrets: anyone who has them can post as your bot. Keep them in environment variables, not in the code.

## Rules

Edit `RULES` at the top of the file. A listing is sent when it matches any rule; every field is optional, prices are in USD.

| Field (Go name) | Meaning |
|---|---|
| `label` (`Label`) | Shown at the start of the message |
| `name` (`Name`) | Part of the item name, any case: `AK-47 \| Redline`, `Karambit`, `(Factory New)` |
| `minPrice`, `maxPrice` (`MinPrice`, `MaxPrice`) | Price range |
| `maxFloat` (`MaxFloat`) | Highest float; items without a float never match |
| `phase` (`Phase`) | Doppler phase, for example `Ruby` or `Phase 2` |
| `sticker` (`Sticker`) | Part of a sticker name, for example `Katowice 2014` or `(Holo)` |
| `minDiscount`, `minListings` (`MinDiscount`, `MinListings`) | At least this far below the cheapest listing of the same name at the last refresh, on names with at least this many listings |

The Python version spells the fields in snake_case (`max_float`, `min_discount`, ...).

An alert can be stale by the time you open it: someone may have bought the listing in the meantime. The feed does not carry the paint seed, so the bot cannot filter by pattern.
