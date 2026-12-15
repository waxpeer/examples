"""Waxpeer CS2 repricer: keeps each of your listings one cent under the cheapest other listing, never below its floor.

pip install requests
WAXPEER_API_KEY=... python repricer.py            # dry run: logs the price changes, changes nothing
WAXPEER_API_KEY=... DRY_RUN=0 python repricer.py  # changes prices for real
"""
import json
import logging
import math
import os
import time

import requests

API_URL = os.environ.get("WAXPEER_API_URL", "https://api.waxpeer.com")
API_KEY = os.environ.get("WAXPEER_API_KEY", "")
DRY_RUN = os.environ.get("DRY_RUN", "1") != "0"

GAME = "csgo"
UNDERCUT_USD = 0.01  # how far under the cheapest other listing to go
MAX_DROP = 0.10      # never more than 10% below the price a listing had when the bot first saw it
FLOORS_USD = {       # optional: never below this price, by item name
    # "AK-47 | Redline (Field-Tested)": 30,
}
CHECK_EVERY_SEC = 150  # a listing's price can change twice per 120 seconds
STATE_FILE = "repricer-state.json"  # remembers each listing's floor across restarts

log = logging.getLogger("repricer")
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


def my_listings() -> list[dict]:
    data = api("GET", "/v1/list-items-steam", {"game": GAME})
    if not data.get("success"):
        raise RuntimeError(f"/v1/list-items-steam: {data.get('msg')}")
    return [{**it, "item_id": str(it["item_id"])} for it in data.get("items") or []]


def cheapest_others(names: list[str], mine: set[str]) -> dict[str, int]:
    """Cheapest listing of each name that is not one of yours."""
    cheapest: dict[str, int] = {}
    for i in range(0, len(names), 50):
        data = api("GET", "/v1/search-items-by-name", {"game": GAME, "names": names[i:i + 50]})
        for it in data.get("items") or []:
            if str(it["item_id"]) in mine:
                continue
            if it["name"] not in cheapest or it["price"] < cheapest[it["name"]]:
                cheapest[it["name"]] = it["price"]
    return cheapest


def load_floors() -> dict[str, int]:
    if not os.path.exists(STATE_FILE):
        return {}
    with open(STATE_FILE) as f:
        return json.load(f)


def target_price(listing: dict, floor: int, other: int | None) -> int:
    if other is None:
        return listing["price"]  # nobody else sells it: keep the price
    return max(other - to_units(UNDERCUT_USD), floor)


def cycle(floors: dict[str, int]):
    # Doppler phases share one name but not one price. Raising an escrow listing takes more penalty reserve from your balance.
    listings = [it for it in my_listings() if not it.get("escrow") and "Doppler" not in it["name"]]
    listed = {it["item_id"] for it in listings}
    for item_id in list(floors):
        if item_id not in listed:
            del floors[item_id]
    for it in listings:
        if it["item_id"] not in floors:
            # Rounded up to a whole cent.
            drop = math.ceil(it["price"] * (1 - MAX_DROP) / 10) * 10
            floors[it["item_id"]] = max(drop, to_units(FLOORS_USD.get(it["name"], 0)), 10)
    with open(STATE_FILE, "w") as f:
        json.dump(floors, f, indent=2)
    if not listings:
        log.info("no listings")
        return

    others = cheapest_others(sorted({it["name"] for it in listings}), listed)
    changes = []
    for it in listings:
        floor, other = floors[it["item_id"]], others.get(it["name"])
        target = target_price(it, floor, other)
        if target == it["price"]:
            continue
        log.info("%s: %s -> %s (cheapest other %s, floor %s)",
                 it["name"], usd(it["price"]), usd(target), usd(other), usd(floor))
        changes.append({"item_id": it["item_id"], "price": target})
    if DRY_RUN or not changes:
        return

    for i in range(0, len(changes), 50):
        res = api("POST", "/v1/edit-items", {"game": GAME}, {"items": changes[i:i + 50]})
        for f in res.get("failed") or []:
            # "item not found": sold, in a trade, or paused while you are offline.
            wait = f" (retry in {math.ceil(f['msBeforeNext'] / 1000)} s)" if f.get("msBeforeNext") else ""
            log.info("not changed %s: %s%s", f.get("item_id"), f.get("msg"), wait)
        log.info("changed %d prices", len(res.get("updated") or []))


def main():
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(message)s")
    if not API_KEY:
        raise SystemExit("Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)")
    log.info("dry run: %s", DRY_RUN)
    floors = load_floors()
    while True:
        try:
            cycle(floors)
        except Exception as e:
            log.warning("cycle failed: %s", e)
        time.sleep(CHECK_EVERY_SEC)


if __name__ == "__main__":
    main()
