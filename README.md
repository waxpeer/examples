# Waxpeer API examples

Runnable examples for the [Waxpeer API](https://docs.waxpeer.com/get-started), the CS2, Dota 2, Rust and TF2 skin marketplace.

| Example | What it does | Guide |
|---|---|---|
| [trading-bot](trading-bot) | CS2 trading and arbitrage bot in Python, Node.js and Go: watches every new listing over Socket.IO, compares it with the market price and buys the ones priced well below it. Dry run by default. | [Build a CS2 trading bot](https://docs.waxpeer.com/trading-bot) |
| [deal-alerts](deal-alerts) | CS2 deal alerts for Telegram and Discord in Python, Node.js and Go: sends the listings that match your rules (name, price, float, phase, sticker, discount to the market) as they appear. No API key. | [CS2 deal alerts for Telegram and Discord](https://docs.waxpeer.com/deal-alerts) |
| [repricer](repricer) | CS2 repricer in Python, Node.js and Go: keeps each of your listings one cent under the cheapest other listing, never below a floor you set. Dry run by default. | [CS2 repricer for your listings](https://docs.waxpeer.com/repricer) |
| [buy-orders](buy-orders) | CS2 buy-order bot in Python, Node.js and Go: keeps one order per item one price step above the best other order, within your price range. Dry run by default. | [CS2 buy-order bot](https://docs.waxpeer.com/buy-orders) |
| [selling](selling) | CS2 selling bot in Python and Node.js: keeps your account online over the trade WebSocket and delivers every sale: sends the Steam trade offer, reports it to Waxpeer and confirms it with your maFile. | [CS2 selling bot](https://docs.waxpeer.com/selling-bot) |
| [prices](prices) | CS2 prices and inventory value in Python, Node.js and Go: exports every item's Waxpeer price to CSV, or values a Steam inventory at Waxpeer and Steam prices. No API key. | [CS2 prices and inventory value](https://docs.waxpeer.com/prices) |

## Links

- API reference: https://docs.waxpeer.com/get-started
- Real-time feed (Socket.IO): https://docs.waxpeer.com/socketio
- Docs index for AI assistants: https://docs.waxpeer.com/llms.txt
- MCP server for AI assistants: https://docs.waxpeer.com/mcp
- API key: [waxpeer.com → Profile → Security](https://waxpeer.com/profile/user?tab=security)
- Support: support@waxpeer.com
