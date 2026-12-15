# CS2 buy-order bot

A bot that keeps one Waxpeer buy order per item at the top: one price step above the best other order, but never below your minimum or above your maximum. In Python, Node.js and Go; all three work the same way. Dry run by default: it logs what it would place or change and changes nothing until you set `DRY_RUN=0`.

1. Read your open orders with [`GET /v2/buy-orders?own=1`](https://docs.waxpeer.com/api/buy-order/buy-orders-v2).
2. Read the other orders for each item with [`GET /v2/buy-orders?name=...`](https://docs.waxpeer.com/api/buy-order/buy-orders-v2) and take the highest one that is not yours and has no filters.
3. Bid one price step above it, within your range. With no other order, bid your minimum.
4. Place the order with [`POST /v2/create-buy-order`](https://docs.waxpeer.com/api/buy-order/create-buy-order-v2) or change its price with [`POST /v2/edit-buy-order`](https://docs.waxpeer.com/api/buy-order/edit-buy-order-v2), every 60 seconds.

When an order is filled, cancelled or removed, the bot logs why from [`GET /v2/buy-order-history`](https://docs.waxpeer.com/api/buy-order/buy-order-history-v2) and does not place it again.

The step-by-step walkthrough is the guide [CS2 buy-order bot](https://docs.waxpeer.com/buy-orders).

## Run

Get your API key at [waxpeer.com → Profile → Security](https://waxpeer.com/profile/user?tab=security). Buy orders need a verified account (KYC), a saved tradelink and a balance: every order must fit your balance, and all your orders together must fit 10 times your balance.

```bash
# Python 3.10+
cd python
pip install -r requirements.txt
WAXPEER_API_KEY=... python buy_orders.py

# Node.js 20+, no dependencies
cd node
WAXPEER_API_KEY=... node buy-orders.mjs

# Go 1.22+, no dependencies
cd go
WAXPEER_API_KEY=... go run .
```

When the log shows the orders you want, run it again with `DRY_RUN=0`.

## Targets

Edit `TARGETS` at the top of the file: one order per item, prices in USD.

| Field (Python, Go) | Meaning |
|---|---|
| `name` | Full item name, for example `AK-47 \| Slate (Field-Tested)` |
| `minPrice` (`min_price`, `MinPrice`) | The bid when nobody else bids; the bot never goes lower |
| `maxPrice` (`max_price`, `MaxPrice`) | The bot never bids higher |
| `amount` (`amount`, `Amount`) | How many to buy, 1 to 250 |

An order buys every listing at or below its price as soon as it appears, at the listing's price, and sends it to your tradelink. Set `maxPrice` to what you are ready to pay for each copy.

The bot keeps the id of each order it placed in `buy-orders-state.json`, in the folder you run it from. An order you placed by hand for a target item is taken over. Orders with filters (float, pattern, stickers) are never touched and are left out of the comparison, since they buy only some copies. To place an order again after it closed, delete its line from the file.

Order prices are multiples of a step: $0.01 below $5, $0.05 from $5, $0.10 from $10, $1 from $100, $5 from $500 and $10 from $1000. An order below 30% of the item's Steam price is refused with `price_too_low`.
