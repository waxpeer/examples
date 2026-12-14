"""Waxpeer CS2 trading bot: watch new listings, buy the ones priced well below the market.

pip install "python-socketio[client]" requests
WAXPEER_API_KEY=... python trading_bot.py            # dry run: logs deals, buys nothing
WAXPEER_API_KEY=... DRY_RUN=0 python trading_bot.py  # buys for real
"""
import logging
import os
import queue
import threading
import time
import uuid
from datetime import date
from urllib.parse import parse_qs, urlparse

import requests
import socketio

API_URL = os.environ.get("WAXPEER_API_URL", "https://api.waxpeer.com")
API_KEY = os.environ.get("WAXPEER_API_KEY", "")
DRY_RUN = os.environ.get("DRY_RUN", "1") != "0"

GAME = "csgo"
MIN_DISCOUNT = 0.15       # listing must be at least 15% below the cheapest other listing
MIN_PROFIT_USD = 1.00     # expected profit after the sell fee
MIN_LISTINGS = 20         # skip illiquid names
MAX_PRICE_USD = 100.00    # most the bot pays for one item
DAILY_BUDGET_USD = 300.00 # most the bot spends per day
PRICES_REFRESH_SEC = 120

log = logging.getLogger("bot")


def usd(units: int) -> str:
    return f"${units / 1000:,.2f}"


def to_units(dollars: float) -> int:
    return round(dollars * 1000)


class Waxpeer:
    def __init__(self, api_key: str):
        self.api_key = api_key
        self.http = requests.Session()

    def get(self, path: str, **params):
        if self.api_key:
            params["api"] = self.api_key
        for _ in range(5):
            r = self.http.get(f"{API_URL}{path}", params=params, timeout=20)
            if r.status_code == 429:
                time.sleep(float(r.headers.get("Retry-After", "5")))
                continue
            r.raise_for_status()
            return r.json()
        raise RuntimeError(f"{path}: still rate limited")

    def user(self) -> dict:
        data = self.get("/v1/user")
        if not data.get("success"):
            raise RuntimeError(f"/v1/user: {data.get('msg')}")
        return data["user"]

    def prices(self) -> dict:
        data = self.get("/v1/prices", game=GAME)
        return {row["name"]: row for row in data["items"]}

    def check_availability(self, item_id: str):
        data = self.get("/v1/check-availability", item_id=item_id)
        for row in data.get("items") or []:
            if str(row.get("item_id")) == item_id:
                return row
        return None

    def buy(self, item_id: str, price: int, partner: str, token: str, project_id: str) -> dict:
        params = dict(item_id=item_id, price=price, partner=partner, token=token, project_id=project_id)
        try:
            return self.get("/v1/buy-one-p2p", **params)
        except requests.Timeout:
            # Same project_id: if the first request went through, this one is refused and charges nothing.
            return self.get("/v1/buy-one-p2p", **params)

    def trades(self, project_ids: list) -> list:
        rows = []
        for i in range(0, len(project_ids), 100):
            data = self.get("/v1/check-many-project-id", id=project_ids[i:i + 100])
            rows += data.get("trades") or []
        return rows


class Bot:
    def __init__(self, api: Waxpeer):
        self.api = api
        self.prices = {}
        self.prices_at = 0.0
        self.candidates = queue.Queue(maxsize=1000)
        self.pending = {}
        self.spent_today = 0
        self.day = date.today()

        me = api.user()
        link = parse_qs(urlparse(me["tradelink"] or "").query)
        if "partner" not in link or "token" not in link:
            raise SystemExit("Set your Steam trade link on waxpeer.com first")
        self.partner, self.token = link["partner"][0], link["token"][0]
        self.sell_fee = float(me.get("sell_fees") or 0.95)
        log.info("balance %s, dry_run=%s", usd(me["wallet"]), DRY_RUN)

    def refresh_prices(self):
        if time.time() - self.prices_at > PRICES_REFRESH_SEC:
            self.prices = self.api.prices()
            self.prices_at = time.time()
            log.info("loaded prices for %d names", len(self.prices))

    def is_deal(self, item: dict):
        # "hold" listings are still under a Steam trade lock, "manual" ones take up to 12 hours.
        if item.get("game") != GAME or item.get("delivery") not in ("instant", "regular"):
            return None
        ref = self.prices.get(item["name"])
        if not ref or ref["count"] < MIN_LISTINGS or item["price"] > to_units(MAX_PRICE_USD):
            return None
        market = ref["min"]  # cheapest listing at the last refresh; swap in another market's price here
        if item["price"] > market * (1 - MIN_DISCOUNT):
            return None
        profit = market * self.sell_fee - item["price"]
        if profit < to_units(MIN_PROFIT_USD):
            return None
        return market, profit

    def on_listing(self, item: dict):
        # Runs on the Socket.IO thread for every event, so only cheap checks here.
        if self.is_deal(item):
            try:
                self.candidates.put_nowait(item)
            except queue.Full:
                pass

    def try_buy(self, item: dict):
        deal = self.is_deal(item)
        if not deal:
            return
        market, profit = deal
        item_id, price = str(item["item_id"]), item["price"]
        if date.today() != self.day:
            self.day, self.spent_today = date.today(), 0
        if self.spent_today + price > to_units(DAILY_BUDGET_USD):
            log.info("daily budget reached, skip %s", item["name"])
            return

        live = self.api.check_availability(item_id)
        if not live or not live.get("selling") or live.get("unlock_at") or live["price"] > price:
            return
        log.info("DEAL %s for %s (market %s, expected profit %s)",
                 item["name"], usd(price), usd(market), usd(profit))
        if DRY_RUN:
            return

        # Count the money and remember the project_id before calling: if the call dies on a
        # timeout, the purchase may still have gone through, and tracking will find it.
        project_id = f"bot-{uuid.uuid4().hex[:24]}"
        self.spent_today += price
        self.pending[project_id] = item["name"]
        res = self.api.buy(item_id, price, self.partner, self.token, project_id)
        if res.get("success"):
            log.info("bought %s for %s, purchase id %s", item["name"], usd(res.get("price", price)), res.get("id"))
        elif "already exists" not in (res.get("msg") or ""):
            self.spent_today -= price
            self.pending.pop(project_id, None)
            log.info("not bought %s: %s", item["name"], res.get("msg"))

    def track_trades(self):
        if not self.pending:
            return
        for t in self.api.trades(list(self.pending)):
            if not t.get("done"):
                continue
            name = self.pending.pop(t["project_id"], t["name"])
            if t["status"] == 5:
                log.info("completed: %s (Steam trade %s)", name, t.get("trade_id"))
            else:
                log.info("cancelled: %s (%s)", name, t.get("reason"))

    def worker(self):
        last_track = 0.0
        while True:
            try:
                self.refresh_prices()
                if time.time() - last_track > 30:
                    self.track_trades()
                    last_track = time.time()
                self.try_buy(self.candidates.get(timeout=1))
            except queue.Empty:
                continue
            except Exception:
                log.exception("worker error")
                time.sleep(5)


def main():
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(message)s")
    if not API_KEY:
        raise SystemExit("Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)")
    bot = Bot(Waxpeer(API_KEY))
    bot.refresh_prices()
    threading.Thread(target=bot.worker, daemon=True).start()

    sio = socketio.Client(reconnection=True)

    @sio.event
    def connect():
        sio.emit("sub", {"name": GAME})
        log.info("listening for new %s listings", GAME)

    @sio.on("new")
    def on_new(item):
        bot.on_listing(item)

    @sio.on("update")
    def on_update(item):
        bot.on_listing(item)  # price drops arrive as updates

    sio.connect("https://waxpeer.com", transports=["websocket"])
    sio.wait()


if __name__ == "__main__":
    main()
