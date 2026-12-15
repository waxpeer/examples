"""Waxpeer CS2 buy-order bot: keeps one buy order per item one price step above the best other order, within your price range.

pip install requests
WAXPEER_API_KEY=... python buy_orders.py            # dry run: logs what it would place or change, changes nothing
WAXPEER_API_KEY=... DRY_RUN=0 python buy_orders.py  # places and changes orders for real
"""
import json
import logging
import os
import time

import requests

API_URL = os.environ.get("WAXPEER_API_URL", "https://api.waxpeer.com")
API_KEY = os.environ.get("WAXPEER_API_KEY", "")
DRY_RUN = os.environ.get("DRY_RUN", "1") != "0"

GAME = "csgo"
# One order per item. min_price: where to start when nobody else bids. max_price: never bid above it. Prices in USD.
TARGETS = [
    {"name": "Spectrum 2 Case", "min_price": 1.80, "max_price": 2.10, "amount": 5},
    {"name": "AK-47 | Slate (Field-Tested)", "min_price": 3.00, "max_price": 3.50, "amount": 2},
]
CHECK_EVERY_SEC = 60
STATE_FILE = "buy-orders-state.json"  # the order the bot placed for each item

log = logging.getLogger("buy-orders")
http = requests.Session()


def usd(units: int) -> str:
    return f"${units / 1000:,.2f}"


def to_units(dollars: float) -> int:
    return round(dollars * 1000)


def api(method: str, path: str, params: dict | None = None, body: dict | None = None):
    params = {**(params or {}), "api": API_KEY}
    for _ in range(5):
        try:
            res = http.request(method, API_URL + path, params=params, json=body, timeout=30)
        except requests.RequestException as e:
            # The exception text holds the URL, and the URL holds the API key.
            raise RuntimeError(f"{path}: {type(e).__name__}") from None
        if res.status_code == 429:
            time.sleep(float(res.headers.get("Retry-After", 10)))
            continue
        if not res.ok:
            raise RuntimeError(f"{path}: HTTP {res.status_code}")
        return res.json()
    raise RuntimeError(f"{path}: still rate limited")


def step(price: int) -> int:
    """An order price must be a multiple of this step."""
    for limit, s in ((5000, 10), (10000, 50), (100000, 100), (500000, 1000), (1000000, 5000)):
        if price < limit:
            return s
    return 10000


def round_down(price: int) -> int:
    return price - price % step(price)


def target_price(target: dict, best_other: int | None) -> int:
    low = to_units(target["min_price"])
    high = round_down(to_units(target["max_price"]))
    wanted = low if best_other is None else best_other + step(best_other)
    return min(round_down(max(wanted, low)), high)


def my_orders() -> list[dict]:
    orders, skip = [], 0
    while True:
        data = api("GET", "/v2/buy-orders", {"own": 1, "game": GAME, "skip": skip})
        if not data.get("success"):
            raise RuntimeError(f"/v2/buy-orders: {data.get('msg')}")
        orders += data["orders"]
        if len(data["orders"]) < 100:
            return orders
        skip += 100


def best_other_order(name: str, mine: set[int]) -> int | None:
    """The highest order of this item that is not yours. Orders with filters buy only some copies, so they are left out."""
    data = api("GET", "/v2/buy-orders", {"name": name, "game": GAME})
    if not data.get("success"):
        raise RuntimeError(f"/v2/buy-orders: {data.get('msg')}")
    for o in data["orders"]:
        if o["id"] not in mine and not o.get("filters"):
            return o["price"]
    return None


def why_closed(order_id: int) -> str:
    data = api("GET", "/v2/buy-order-history", {"game": GAME, "limit": 100})
    events = [e for e in data.get("history") or [] if e.get("order_id") == order_id]
    if not events:
        return "closed"
    filled = sum(e["kind"] == "filled" for e in events)
    cancel = next((e for e in events if e["kind"] == "cancelled"), None)
    return f"{filled} bought" + (f", cancelled: {cancel['reason']}" if cancel else "")


def load_state() -> dict:
    if not os.path.exists(STATE_FILE):
        return {}
    with open(STATE_FILE) as f:
        return json.load(f)


def cycle(state: dict):
    orders = my_orders()
    by_id = {o["id"]: o for o in orders}

    for target in TARGETS:
        name = target["name"]
        placed = state.get(name)
        if placed and placed.get("done"):
            continue
        order = by_id.get(placed["id"]) if placed else None
        if placed and not order:
            # Filled, cancelled for lack of balance, or removed by hand: the bot does not place it again.
            log.info("%s: order %s is closed (%s)", name, placed["id"], why_closed(placed["id"]))
            state[name] = {**placed, "done": True}
            continue
        if not order:
            # An order you placed by hand for this item is taken over.
            order = next((o for o in orders if o["name"] == name and not o.get("filters")), None)

        best_other = best_other_order(name, set(by_id))
        price = target_price(target, best_other)
        why = (f"best other order {'none' if best_other is None else usd(best_other)}, "
               f"range {usd(to_units(target['min_price']))}-{usd(to_units(target['max_price']))}")

        if not order:
            log.info("%s: place %d at %s (%s)", name, target["amount"], usd(price), why)
            if DRY_RUN:
                continue
            res = api("POST", "/v2/create-buy-order", body={"name": name, "game": GAME, "price": price, "amount": target["amount"]})
            if not res.get("success"):
                log.info("%s: not placed: %s %s", name, res.get("code"), res.get("msg"))
                continue
            state[name] = {"id": res["order"]["id"]}
        elif order["price"] != price:
            log.info("%s: %s -> %s, %d/%d bought (%s)", name, usd(order["price"]), usd(price), order["filled"], order["amount"], why)
            state[name] = {"id": order["id"]}
            if DRY_RUN:
                continue
            res = api("POST", "/v2/edit-buy-order", body={"id": order["id"], "price": price, "amount": order["amount"]})
            if not res.get("success"):
                log.info("%s: not changed: %s %s", name, res.get("code"), res.get("msg"))
        else:
            state[name] = {"id": order["id"]}
    with open(STATE_FILE, "w") as f:
        json.dump(state, f, indent=2)


def main():
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(message)s")
    if not API_KEY:
        raise SystemExit("Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)")
    log.info("dry run: %s", DRY_RUN)
    state = load_state()
    while True:
        try:
            cycle(state)
        except Exception as e:
            log.warning("cycle failed: %s", e)
        time.sleep(CHECK_EVERY_SEC)


if __name__ == "__main__":
    main()
