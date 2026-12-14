"""Waxpeer CS2 deal alerts: watch new listings and price drops, send the matching ones to Telegram or Discord.

pip install "python-socketio[client]" requests
python deal_alerts.py                                           # prints alerts
TELEGRAM_BOT_TOKEN=... TELEGRAM_CHAT_ID=... python deal_alerts.py
DISCORD_WEBHOOK_URL=... python deal_alerts.py
"""
import logging
import os
import re
import threading
import time
from collections import deque

import requests
import socketio

API_URL = "https://api.waxpeer.com"
SITE_URL = "https://waxpeer.com"
TELEGRAM_API_URL = os.environ.get("TELEGRAM_API_URL", "https://api.telegram.org")
TELEGRAM_BOT_TOKEN = os.environ.get("TELEGRAM_BOT_TOKEN", "")
TELEGRAM_CHAT_ID = os.environ.get("TELEGRAM_CHAT_ID", "")
DISCORD_WEBHOOK_URL = os.environ.get("DISCORD_WEBHOOK_URL", "")

GAME = "csgo"
# A listing is sent when it matches any rule. Every field is optional; prices in USD.
RULES = [
    {"label": "Low-float Redline", "name": "AK-47 | Redline (Field-Tested)", "max_float": 0.16, "max_price": 40},
    {"label": "Kato 14 sticker", "sticker": "Katowice 2014"},
    {"label": "25% below market", "min_discount": 0.25, "min_listings": 20, "min_price": 5},
]
PRICES_REFRESH_SEC = 120
SEND_INTERVAL_SEC = 3  # Telegram allows 20 messages a minute in a group
QUEUE_LIMIT = 50       # alerts beyond this are dropped, not delayed

log = logging.getLogger("alerts")


def usd(units: int) -> str:
    return f"${units / 1000:,.2f}"


def to_units(dollars: float) -> int:
    return round(dollars * 1000)


def slug(name: str) -> str:
    return re.sub(r"[^a-zA-Z0-9]+", "-", name).strip("-").lower()


class Alerts:
    def __init__(self):
        self.prices: dict[str, dict] = {}
        self.alerted: dict[str, int] = {}  # item_id -> price of the last alert
        self.outbox: deque[str] = deque()
        self.dropped = 0
        self.lock = threading.Lock()
        self.http = requests.Session()

    def refresh_prices(self):
        res = self.http.get(f"{API_URL}/v1/prices", params={"game": GAME}, timeout=30)
        res.raise_for_status()
        self.prices = {row["name"]: row for row in res.json()["items"]}
        log.info("loaded prices for %d names", len(self.prices))

    def matches(self, rule: dict, item: dict) -> bool:
        name, price = item["name"], item["price"]
        flt = item.get("float") or 0
        if rule.get("name") and rule["name"].lower() not in name.lower():
            return False
        if "max_price" in rule and price > to_units(rule["max_price"]):
            return False
        if "min_price" in rule and price < to_units(rule["min_price"]):
            return False
        if "max_float" in rule and not 0 < flt <= rule["max_float"]:
            return False
        if rule.get("phase") and rule["phase"].lower() not in (item.get("phase") or "").lower():
            return False
        if rule.get("sticker") and not any(rule["sticker"].lower() in s.lower() for s in item.get("sticker_names") or []):
            return False
        if "min_discount" in rule:
            ref = self.prices.get(name)
            if not ref or ref["count"] < rule.get("min_listings", 1):
                return False
            if price > ref["min"] * (1 - rule["min_discount"]):
                return False
        return True

    def format(self, rule: dict, item: dict) -> str:
        ref = self.prices.get(item["name"])
        price = usd(item["price"])
        if ref and ref["min"] > item["price"]:
            off = round((1 - item["price"] / ref["min"]) * 100)
            price += f", {off}% below the cheapest listing ({usd(ref['min'])})"
        details = []
        if item.get("float"):
            details.append(f"float {item['float']:.4f}")
        if item.get("phase"):
            details.append(item["phase"])
        if item.get("sticker_names"):
            details.append(", ".join(s.removeprefix("Sticker | ") for s in item["sticker_names"]))
        details.append(f"delivery: {item.get('delivery')}")
        link = f"{SITE_URL}/{slug(item['name'])}/item?id={item['item_id']}"
        return "\n".join([f"{rule['label']}: {item['name']}", price, " · ".join(details), link])

    def on_listing(self, item: dict):
        # Runs for every feed event, so only cheap checks here.
        if item.get("game") != GAME or not item.get("name") or not item.get("price"):
            return
        last = self.alerted.get(item["item_id"])
        if last is not None and item["price"] >= last:
            return
        rule = next((r for r in RULES if self.matches(r, item)), None)
        if not rule:
            return
        self.alerted[item["item_id"]] = item["price"]
        if len(self.alerted) > 100_000:
            self.alerted.clear()
        with self.lock:
            if len(self.outbox) >= QUEUE_LIMIT:
                self.dropped += 1
                return
            self.outbox.append(self.format(rule, item))

    def post(self, url: str, body: dict):
        for _ in range(3):
            try:
                res = self.http.post(url, json=body, timeout=20)
            except requests.RequestException as e:
                # The exception text holds the URL, and the Telegram URL holds the token.
                raise RuntimeError(type(e).__name__) from None
            if res.ok:
                return
            try:
                data = res.json()
            except ValueError:
                data = {}
            if res.status_code != 429:
                raise RuntimeError(f"HTTP {res.status_code}: {data.get('description') or data.get('message') or ''}")
            # Telegram puts the wait in parameters.retry_after, Discord in retry_after.
            wait = (data.get("parameters") or {}).get("retry_after") or data.get("retry_after") or 5
            log.info("rate limited, waiting %s s", wait)
            time.sleep(wait)
        raise RuntimeError("still rate limited")

    def send(self, text: str):
        telegram = TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID
        if telegram:
            try:
                self.post(f"{TELEGRAM_API_URL}/bot{TELEGRAM_BOT_TOKEN}/sendMessage",
                          {"chat_id": TELEGRAM_CHAT_ID, "text": text})
            except RuntimeError as e:
                log.warning("Telegram: %s", e)
        if DISCORD_WEBHOOK_URL:
            try:
                self.post(DISCORD_WEBHOOK_URL, {"content": text, "allowed_mentions": {"parse": []}})
            except RuntimeError as e:
                log.warning("Discord: %s", e)
        if not telegram and not DISCORD_WEBHOOK_URL:
            log.info("ALERT\n%s", text)

    def sender(self):
        while True:
            with self.lock:
                text = self.outbox.popleft() if self.outbox else None
                dropped, self.dropped = self.dropped, 0
            if dropped:
                log.warning("queue full, dropped %d alerts", dropped)
            if text is None:
                time.sleep(0.5)
                continue
            self.send(text)
            time.sleep(SEND_INTERVAL_SEC)

    def price_refresher(self):
        while True:
            time.sleep(PRICES_REFRESH_SEC)
            try:
                self.refresh_prices()
            except Exception as e:
                log.warning("prices: %s", e)


def main():
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(message)s")
    alerts = Alerts()
    alerts.refresh_prices()
    threading.Thread(target=alerts.price_refresher, daemon=True).start()
    threading.Thread(target=alerts.sender, daemon=True).start()

    sio = socketio.Client(reconnection=True)

    @sio.event
    def connect():
        sio.emit("sub", {"name": GAME})
        log.info("watching %s listings, %d rules", GAME, len(RULES))

    sio.on("new", alerts.on_listing)
    sio.on("update", alerts.on_listing)
    sio.on("removed", lambda item: alerts.alerted.pop(item.get("item_id"), None))

    sio.connect(SITE_URL, transports=["websocket"])
    sio.wait()


if __name__ == "__main__":
    main()
