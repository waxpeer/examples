"""Waxpeer prices: export every item's price to CSV, or value a Steam inventory at Waxpeer and Steam prices.

pip install requests
python prices.py                     # all CS2 prices -> prices.csv
python prices.py 76561198000000000   # that account's CS2 inventory -> inventory.csv
GAME=rust python prices.py ...       # csgo (default), dota2, tf2 or rust
"""
import csv
import os
import re
import sys
import time
from collections import Counter

import requests

API_URL = os.environ.get("WAXPEER_API_URL", "https://api.waxpeer.com")
GAME = os.environ.get("GAME", "csgo")
STEAM_APP = {"csgo": 730, "dota2": 570, "tf2": 440, "rust": 252490}

http = requests.Session()


def usd(units) -> str:
    return "" if units is None else f"{units / 1000:.3f}"


def waxpeer_prices() -> dict:
    """Every item with at least one listing on Waxpeer: name -> {min, count, steam_price}. No API key needed."""
    r = http.get(f"{API_URL}/v1/prices", params={"game": GAME}, timeout=60)
    r.raise_for_status()
    return {row["name"]: row for row in r.json()["items"]}


def steam_inventory(steam_id: str) -> Counter:
    """Count the account's marketable items by name, from Steam's public inventory."""
    url = f"https://steamcommunity.com/inventory/{steam_id}/{STEAM_APP[GAME]}/2"
    params = {"l": "english", "count": 2000}
    headers = {"Accept-Encoding": "identity"}  # with the default gzip, deflate, zstd Steam kept answering 429 to requests
    counts = Counter()
    while True:
        for wait in (15, 30, 60, None):  # Steam limits this endpoint per IP and answers 429 in bursts
            r = http.get(url, params=params, headers=headers, timeout=30)
            if r.status_code != 429 or wait is None:
                break
            print(f"Steam rate limit, retrying in {wait} s")
            time.sleep(wait)
        if r.status_code == 403:
            sys.exit("Steam says the inventory is private: set it to public in the Steam privacy settings")
        if r.status_code == 401:
            sys.exit("Steam has no inventory for this game on that account: it has no items in it")
        if r.status_code == 429:
            sys.exit("Steam rate limit: try again in a few minutes")
        r.raise_for_status()
        page = r.json() or {}
        names = {
            (d["classid"], d["instanceid"]): d["market_hash_name"]
            for d in page.get("descriptions") or []
            if d.get("marketable")
        }
        for a in page.get("assets") or []:
            name = names.get((a["classid"], a["instanceid"]))
            if name:
                counts[name] += int(a.get("amount", 1))
        if not page.get("more_items"):
            return counts
        params["start_assetid"] = page["last_assetid"]
        time.sleep(2)


def export_prices(prices: dict):
    with open("prices.csv", "w", newline="", encoding="utf-8") as f:
        w = csv.writer(f, lineterminator="\n")
        w.writerow(["name", "waxpeer_min_usd", "waxpeer_listings", "steam_usd"])
        for name, p in sorted(prices.items()):
            w.writerow([name, usd(p["min"]), p["count"], usd(p.get("steam_price") or None)])
    print(f"wrote {len(prices)} {GAME} prices to prices.csv")


def value_inventory(steam_id: str, prices: dict):
    counts = steam_inventory(steam_id)
    rows, unpriced = [], []
    for name, qty in counts.items():
        p = prices.get(name)
        if not p:
            unpriced.append(name)  # nobody lists it on Waxpeer right now
            continue
        steam = p.get("steam_price") or None
        rows.append({
            "name": name, "qty": qty, "min": p["min"], "listings": p["count"], "steam": steam,
            "value": p["min"] * qty, "steam_value": steam * qty if steam else None,
        })
    rows.sort(key=lambda r: (-r["value"], r["name"]))

    with open("inventory.csv", "w", newline="", encoding="utf-8") as f:
        w = csv.writer(f, lineterminator="\n")
        w.writerow(["name", "qty", "waxpeer_min_usd", "waxpeer_listings", "steam_usd", "value_usd", "steam_value_usd"])
        for r in rows:
            w.writerow([r["name"], r["qty"], usd(r["min"]), r["listings"], usd(r["steam"]),
                        usd(r["value"]), usd(r["steam_value"])])
        for name in sorted(unpriced):
            w.writerow([name, counts[name], "", 0, "", "", ""])

    for r in rows[:10]:
        print(f"{r['qty']:>4} x {r['name'][:60]:<60} {usd(r['value']):>10}")
    total = sum(r["value"] for r in rows)
    steam_total = sum(r["steam_value"] or 0 for r in rows)
    print(f"{sum(counts.values())} marketable items, {len(unpriced)} names with no Waxpeer listing")
    print(f"value at the lowest Waxpeer price: ${usd(total)} (Steam: ${usd(steam_total)}), full list in inventory.csv")


def main():
    if GAME not in STEAM_APP:
        sys.exit(f"GAME must be one of {', '.join(STEAM_APP)}")
    steam_id = sys.argv[1] if len(sys.argv) > 1 else None
    if steam_id and not re.fullmatch(r"\d{17}", steam_id):
        sys.exit("pass the 17-digit SteamID64, e.g. 76561198000000000")
    prices = waxpeer_prices()
    if steam_id:
        value_inventory(steam_id, prices)
    else:
        export_prices(prices)


if __name__ == "__main__":
    main()
