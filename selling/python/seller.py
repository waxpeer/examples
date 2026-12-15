"""Waxpeer selling bot: keeps your Steam account online on Waxpeer and sends the trade offer for every item you sell.

read -rs STEAM_PASSWORD && export STEAM_PASSWORD   # only for the first run, to sign in to Steam
WAXPEER_API_KEY=... MAFILE=path/to/<steamid>.maFile python seller.py
"""
import asyncio
import base64
import json
import os
import re
import time
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import parse_qs, urlparse

import aiohttp
import websockets
from aiosteampy import SteamClient

API_URL = os.environ.get("WAXPEER_API_URL", "https://api.waxpeer.com")
SOCKET_URL = os.environ.get("WAXPEER_SOCKET_URL", "wss://wssex.waxpeer.com")
API_KEY = os.environ.get("WAXPEER_API_KEY", "")
MAFILE = json.loads(Path(os.environ.get("MAFILE", "account.maFile")).read_text())

SOURCE = "waxpeer-examples-seller"  # names your client to Waxpeer
SESSION_FILE = Path("steam-session.json")  # your Steam refresh token: lets the bot start again without a password
STATE_FILE = Path("seller-state.json")  # the offer sent for each sale, so a sale never gets a second offer
RENEW_BEFORE_SEC = 2 * 3600  # Steam access tokens live 24 hours; get a new one 2 hours before the end
COMMUNITY = "https://steamcommunity.com"


def log(*args):
    print(datetime.now(timezone.utc).isoformat(timespec="milliseconds"), *args, flush=True)


async def api(http, method, path, body=None):
    try:
        async with http.request(method, API_URL + path, params={"api": API_KEY}, json=body,
                                timeout=aiohttp.ClientTimeout(total=30)) as res:
            if res.status != 200:
                raise RuntimeError(f"{path}: HTTP {res.status}")
            return await res.json(content_type=None)
    except aiohttp.ClientError as err:  # its message holds the URL, and the URL holds your key
        raise RuntimeError(f"{path}: {type(err).__name__}") from None


state = json.loads(STATE_FILE.read_text()) if STATE_FILE.exists() else {}


def save_state():
    STATE_FILE.write_text(json.dumps(state, indent=2))


class Seller:
    def __init__(self, http, me):
        self.http = http
        self.me = me
        self.steam = SteamClient(int(me["id64"]), MAFILE["account_name"], os.environ.get("STEAM_PASSWORD", ""),
                                 MAFILE["shared_secret"], MAFILE["identity_secret"])
        self.access_expires = 0
        self.ws = None
        self.tasks = set()  # asyncio keeps only weak references to tasks

    # Steam: sign in once with the password and the maFile's Guard code, then keep the refresh token.
    async def sign_in(self):
        if SESSION_FILE.exists():
            self.steam.refresh_token = json.loads(SESSION_FILE.read_text())["refreshToken"]
            return
        if not os.environ.get("STEAM_PASSWORD"):
            raise RuntimeError("first run: set STEAM_PASSWORD to sign in to Steam")
        await self.steam.login()
        self.save_session()
        log("signed in to Steam")

    def save_session(self):
        SESSION_FILE.write_text(json.dumps({"refreshToken": self.steam.refresh_token}))
        SESSION_FILE.chmod(0o600)

    async def renew_steam_session(self):
        saved = self.steam.refresh_token
        await self.steam.refresh_access_token()
        self.access_expires = self.steam.access_token_decoded["exp"]
        if self.steam.refresh_token != saved:  # Steam may move the session to a new refresh token
            self.save_session()
        log("Steam session ready until", datetime.fromtimestamp(self.access_expires, timezone.utc).isoformat())
        await self.send_steam_token()

    # Going online also needs the access token at POST /v1/user/steam-token, in base64, once an hour.
    async def send_steam_token(self):
        token = base64.b64encode(self.steam.access_token.encode()).decode()
        r = await api(self.http, "POST", "/v1/user/steam-token", {"token": token})
        if not r.get("success"):
            log("Waxpeer did not take the Steam token:", r.get("msg"))

    # Waxpeer: the trade WebSocket keeps you online and sends a send-trade job for every sale.
    async def run_socket(self):
        while True:
            try:
                async with websockets.connect(SOCKET_URL) as ws:
                    self.ws = ws
                    await ws.send(json.dumps({
                        "name": "auth", "steamid": self.me["id64"], "waxApi": API_KEY,
                        "accessToken": self.steam.access_token, "tradeurl": self.me["tradelink"], "source": SOURCE,
                    }))
                    log("trade socket connected")
                    pinger = asyncio.create_task(self.ping(ws))
                    try:
                        async for raw in ws:
                            task = asyncio.create_task(self.on_message(ws, json.loads(raw)))
                            self.tasks.add(task)
                            task.add_done_callback(self.tasks.discard)
                    finally:
                        pinger.cancel()
            except (OSError, websockets.WebSocketException) as err:
                log("trade socket error:", err)
            log("trade socket closed")
            await asyncio.sleep(5)

    @staticmethod
    async def ping(ws):
        while True:
            await asyncio.sleep(25)
            await ws.send(json.dumps({"name": "ping"}))

    @staticmethod
    async def reply(ws, message_id, data):
        if message_id:
            await ws.send(json.dumps({"messageId": message_id, "data": data}))

    async def on_message(self, ws, msg):
        try:
            name, data, message_id = msg.get("name"), msg.get("data") or {}, msg.get("messageId")
            if name == "user_change":
                log("online:", data.get("can_p2p"))
            elif name == "send-trade":
                await self.send_trade(ws, message_id, data)
            elif name == "cancelTrade":
                await self.cancel_offer(data["trade_id"])
                await self.reply(ws, message_id, {"status": 200, "value": "cancelled"})
            elif name == "accept_withdraw":
                await self.reply(ws, message_id, {"status": 400, "value": "this bot only sells", "error": True})
            elif name == "disconnect":  # the access token is about to run out
                await self.renew_steam_session()
                await ws.close()
        except Exception as err:
            log("error:", err)

    async def send_trade(self, ws, message_id, job):
        waxid, offer_json, tradelink = job["waxid"], job["json_tradeoffer"], job["tradelink"]
        give = offer_json.get("me", {}).get("assets") or []
        take = offer_json.get("them", {}).get("assets") or []
        done = state.get(waxid)
        if done and done.get("offer_id"):
            await self.reply(ws, message_id, {"status": 200, "value": {"tradeofferid": done["offer_id"]}})
            return
        if done and done.get("sending"):
            # An earlier send had no clear answer. Steam may have made that offer, so never send a second one.
            await self.reply(ws, message_id, {"status": 409, "value": "an earlier send for this sale had no answer",
                                              "error": True})
            return
        if not give or take:
            await self.reply(ws, message_id, {"status": 400, "value": "a sale only gives items", "error": True})
            log("refused a job that is not a plain sale:", waxid)
            return
        now = parse_time(job["now"]) if job.get("now") else time.time()
        if parse_time(job["send_until"]) - now < 60:
            await self.reply(ws, message_id, {"status": 400, "value": "too late to send", "error": True})
            return

        state[waxid] = {"sending": True}
        save_state()
        token = parse_qs(urlparse(tradelink).query).get("token", [""])[0]
        form = {
            "sessionid": self.steam.session_id,
            "serverid": "1",
            "partner": str(job["partner"]),
            "tradeoffermessage": job.get("tradeoffermessage") or "",
            "json_tradeoffer": json.dumps(offer_json),
            "captcha": "",
            "trade_offer_create_params": json.dumps({"trade_offer_access_token": token} if token else {}),
        }
        try:
            async with self.steam.session.post(f"{COMMUNITY}/tradeoffer/new/send", data=form, raise_for_status=False,
                                               headers={"Referer": tradelink, "Origin": COMMUNITY}) as res:
                status, text = res.status, await res.text()
        except Exception as err:  # no answer: Steam may have made the offer
            await self.reply(ws, message_id, {"status": 502, "value": str(err), "error": True})
            log(f"no answer from Steam for {waxid}:", err)
            return
        try:
            sent = json.loads(text)
        except ValueError:
            sent = {}
        offer_id = sent.get("tradeofferid")
        if not offer_id:
            why = sent.get("strError") or f"HTTP {status}"
            # Timeout (16), ServiceUnavailable (20) and gateway errors leave it open whether Steam made the offer.
            if status not in (502, 503, 504) and not re.search(r"\((16|20)\)\s*$", why):
                del state[waxid]  # no offer exists, a later job may try again
            save_state()
            await self.reply(ws, message_id, {"status": 502, "value": why, "error": True})
            log(f"Steam did not send the offer for {waxid}:", why)
            if not sent:  # a page instead of JSON: the session has run out
                await self.renew_steam_session()
            return
        state[waxid] = {"offer_id": offer_id}
        save_state()
        await self.reply(ws, message_id, {"status": 200, "value": {"tradeofferid": offer_id}})
        log("sent offer", offer_id, "for sale", waxid)
        await self.report_offer(waxid, offer_id, bool(sent.get("needs_mobile_confirmation")))

    # Tell Waxpeer the offer id before confirming. Confirm only if Waxpeer took it.
    async def report_offer(self, waxid, offer_id, needs_confirmation):
        for _ in range(5):
            try:
                r = await api(self.http, "POST", "/v1/steam-trade", {"waxid": waxid, "tradeid": offer_id})
            except RuntimeError as err:
                r = {"msg": str(err)}
            if r.get("success"):
                if needs_confirmation:
                    await self.confirm_offer(offer_id)
                return
            if "already have created offer" in (r.get("msg") or "").lower():
                log(f"Waxpeer holds another offer for {waxid}: cancelling {offer_id}")
                await self.cancel_offer(offer_id)
                return
            log(f"Waxpeer did not take offer {offer_id}:", r.get("msg"))
            await asyncio.sleep(3)
        log("offer", offer_id, "stays unconfirmed: Waxpeer never took it")

    async def confirm_offer(self, offer_id):
        for _ in range(3):
            try:
                await self.steam.confirm_trade_offer(int(offer_id))
                log("confirmed offer", offer_id)
                return
            except Exception as err:
                log(f"confirmation of {offer_id} failed:", err)
                await asyncio.sleep(5)
        log("confirm offer", offer_id, "in the Steam app before the deadline")

    async def cancel_offer(self, offer_id):
        await self.steam.cancel_trade_offer(int(offer_id))
        log("cancelled offer", offer_id)

    async def keep_session(self):
        minute = 0
        while True:
            await asyncio.sleep(60)
            minute += 1
            try:
                if self.access_expires - time.time() < RENEW_BEFORE_SEC:
                    await self.renew_steam_session()
                    if self.ws:
                        await self.ws.close()  # reconnect with the new token
                elif minute % 60 == 0:
                    await self.send_steam_token()
            except Exception as err:
                log("Steam session renewal failed:", err)


def parse_time(value):
    if str(value).isdigit():
        return int(value)
    return datetime.fromisoformat(str(value).replace("Z", "+00:00")).timestamp()


async def main():
    async with aiohttp.ClientSession() as http:
        user = await api(http, "GET", "/v1/user")
        if not user.get("success"):
            raise RuntimeError(f"/v1/user: {user.get('msg')}")
        seller = Seller(http, user["user"])
        try:
            await seller.sign_in()
            await seller.renew_steam_session()
            await asyncio.gather(seller.run_socket(), seller.keep_session())
        finally:
            await seller.steam.session.close()


if __name__ == "__main__":
    try:
        asyncio.run(main())
    except KeyboardInterrupt:
        pass
