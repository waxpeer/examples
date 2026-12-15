# CS2 selling bot for Waxpeer

A bot that keeps your Steam account online on Waxpeer and delivers every item you sell: it sends the Steam trade offer, tells Waxpeer the offer id, then confirms the offer with your maFile. In Python and Node.js; both work the same way. There is no Go version: Go has no maintained library for Steam sign-in, trade offers and mobile confirmations.

1. Sign in to Steam once with your password and a Steam Guard code from your maFile, and keep the refresh token in `steam-session.json`. Later runs start from that file and need no password.
2. Turn the refresh token into a Steam web session. Its access token lives 24 hours; the bot gets a new one 2 hours before the end.
3. Connect to the trade WebSocket `wss://wssex.waxpeer.com` and send `auth` with your API key and the Steam access token. The bot also gives the token to [`POST /v1/user/steam-token`](https://docs.waxpeer.com/api/user/steam-token) after every renewal and once an hour. That puts you online.
4. For every `send-trade` job: send the offer exactly as Waxpeer describes it, answer the job with the offer id, report it with [`POST /v1/steam-trade`](https://docs.waxpeer.com/api/sell-items/steam-trade), and confirm it only when Waxpeer answers `success`.

The step-by-step walkthrough is the guide [CS2 selling bot](https://docs.waxpeer.com/selling-bot).

## Before you start

- A Waxpeer account with a trade URL, and its API key from [waxpeer.com → Profile → Security](https://waxpeer.com/profile/user?tab=security).
- The maFile of the Steam account (Steam Desktop Authenticator and similar tools make one). The bot needs its `shared_secret` for the sign-in and `identity_secret` for confirmations.
- Items listed for sale, on waxpeer.com or with [`POST /v1/list-items-steam`](https://docs.waxpeer.com/api/sell-items/list-items-steam-post). The [repricer](../repricer) keeps their prices.
- Nothing else online for the same account: the Waxpeer extension, app or another bot. Waxpeer gives each sale to the newest connection only.

## Run

```bash
# Node.js 22+
cd node
npm install
read -rs STEAM_PASSWORD && export STEAM_PASSWORD   # first run only
WAXPEER_API_KEY=... MAFILE=path/to/<steamid>.maFile node seller.mjs

# Python 3.10+
cd python
pip install -r requirements.txt
read -rs STEAM_PASSWORD && export STEAM_PASSWORD   # first run only
WAXPEER_API_KEY=... MAFILE=path/to/<steamid>.maFile python seller.py
```

Keep it running: a sale you do not send in time is cancelled. `steam-session.json` lets anyone with the file act as your Steam account on the web; the bot writes it readable only by you. Delete it to sign out, and sign in again when Steam stops taking it.

## Files

| File | What it holds |
|---|---|
| `steam-session.json` | Your Steam refresh token |
| `seller-state.json` | The offer id sent for each sale. A sale never gets a second offer, also after a restart; if a send had no clear answer from Steam, the bot leaves that sale alone rather than risk a second offer |

## What it does not do

- Buy: `accept_withdraw` jobs (offers to your account from Waxpeer) are refused.
- Check prices or list items: see [repricer](../repricer).
- Read float or stickers: Waxpeer chooses which of your items a sale takes, and the bot sends exactly those.
