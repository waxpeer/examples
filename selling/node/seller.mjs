// Waxpeer selling bot: keeps your Steam account online on Waxpeer and sends the trade offer for every item you sell.
//
// read -rs STEAM_PASSWORD && export STEAM_PASSWORD   # only for the first run, to sign in to Steam
// WAXPEER_API_KEY=... MAFILE=path/to/<steamid>.maFile node seller.mjs
import { chmodSync, existsSync, readFileSync, writeFileSync } from 'node:fs';
import { promisify } from 'node:util';
import { setTimeout as sleep } from 'node:timers/promises';
import { LoginSession, EAuthSessionGuardType, EAuthTokenPlatformType } from 'steam-session';
import SteamCommunity from 'steamcommunity';
import SteamTotp from 'steam-totp';
import TradeOfferManager from 'steam-tradeoffer-manager';

const API_URL = process.env.WAXPEER_API_URL || 'https://api.waxpeer.com';
const SOCKET_URL = process.env.WAXPEER_SOCKET_URL || 'wss://wssex.waxpeer.com';
const API_KEY = process.env.WAXPEER_API_KEY || '';
const MAFILE = JSON.parse(readFileSync(process.env.MAFILE || 'account.maFile', 'utf8'));

const SOURCE = 'waxpeer-examples-seller'; // names your client to Waxpeer
const SESSION_FILE = 'steam-session.json'; // your Steam refresh token: lets the bot start again without a password
const STATE_FILE = 'seller-state.json'; // the offer sent for each sale, so a sale never gets a second offer
const RENEW_BEFORE_SEC = 2 * 3600; // Steam access tokens live 24 hours; get a new one 2 hours before the end

const log = (...args) => console.log(new Date().toISOString(), ...args);

async function api(method, path, body) {
  const url = new URL(API_URL + path);
  url.searchParams.set('api', API_KEY);
  const res = await fetch(url, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
    signal: AbortSignal.timeout(30_000),
  });
  if (!res.ok) throw new Error(`${path}: HTTP ${res.status}`);
  return await res.json();
}

const state = existsSync(STATE_FILE) ? JSON.parse(readFileSync(STATE_FILE, 'utf8')) : {};
const saveState = () => writeFileSync(STATE_FILE, JSON.stringify(state, null, 2));

// Steam: sign in once with the password and the maFile's Guard code, then keep the refresh token.
const community = new SteamCommunity();
const offers = new TradeOfferManager({ community, language: 'en' });
const steam = new LoginSession(EAuthTokenPlatformType.WebBrowser);
let accessToken = '';
let accessExpires = 0;

async function signIn() {
  if (existsSync(SESSION_FILE)) {
    steam.refreshToken = JSON.parse(readFileSync(SESSION_FILE, 'utf8')).refreshToken;
    return;
  }
  if (!process.env.STEAM_PASSWORD) throw new Error('first run: set STEAM_PASSWORD to sign in to Steam');
  const done = new Promise((resolve, reject) => {
    steam.once('authenticated', resolve);
    steam.once('error', reject);
    steam.once('timeout', () => reject(new Error('Steam sign-in timed out')));
  });
  const started = await steam.startWithCredentials({
    accountName: MAFILE.account_name,
    password: process.env.STEAM_PASSWORD,
    steamGuardCode: SteamTotp.generateAuthCode(MAFILE.shared_secret),
  });
  if (started.actionRequired) {
    // Steam did not take the code sent with the password. A code works once, so wait for the next one.
    log('Steam asks for', started.validActions.map(a => EAuthSessionGuardType[a.type]).join(', '));
    await sleep((31 - (Date.now() / 1000) % 30) * 1000);
    await steam.submitSteamGuardCode(SteamTotp.generateAuthCode(MAFILE.shared_secret));
  }
  await done;
  saveSession();
  log('signed in to Steam');
}

function saveSession() {
  writeFileSync(SESSION_FILE, JSON.stringify({ refreshToken: steam.refreshToken }));
  chmodSync(SESSION_FILE, 0o600);
}

// The token part of a "steamid||token" cookie, for one domain when given.
function cookieToken(cookies, name, domain) {
  const cookie = cookies.find(c => c.startsWith(name + '=') && (!domain || c.includes('Domain=' + domain)));
  return cookie && decodeURIComponent(cookie.split(';')[0].slice(name.length + 1)).split('||')[1];
}

async function renewSteamSession() {
  const cookies = await steam.getWebCookies();
  await promisify(offers.setCookies.bind(offers))(cookies);
  accessToken = cookieToken(cookies, 'steamLoginSecure', 'steamcommunity.com');
  accessExpires = JSON.parse(Buffer.from(accessToken.split('.')[1], 'base64url')).exp * 1000;
  const renewed = cookieToken(cookies, 'steamRefresh_steam');
  if (renewed && renewed !== steam.refreshToken) { // Steam may move the session to a new refresh token
    steam.refreshToken = renewed;
    saveSession();
  }
  log('Steam session ready until', new Date(accessExpires).toISOString());
  await sendSteamToken();
}

// Going online also needs the access token at POST /v1/user/steam-token, in base64, once an hour.
async function sendSteamToken() {
  const r = await api('POST', '/v1/user/steam-token', { token: Buffer.from(accessToken).toString('base64') });
  if (!r.success) log('Waxpeer did not take the Steam token:', r.msg);
}

// Waxpeer: the trade WebSocket keeps you online and sends a send-trade job for every sale.
let socket = null;
let me = null;

function connect() {
  const ws = new WebSocket(SOCKET_URL);
  socket = ws;
  let ping;
  ws.onopen = () => {
    ws.send(JSON.stringify({
      name: 'auth', steamid: me.id64, waxApi: API_KEY, accessToken, tradeurl: me.tradelink, source: SOURCE,
    }));
    ping = setInterval(() => ws.send(JSON.stringify({ name: 'ping' })), 25_000);
    log('trade socket connected');
  };
  ws.onmessage = event => onMessage(ws, JSON.parse(event.data)).catch(err => log('error:', err.message));
  ws.onclose = event => {
    clearInterval(ping);
    log('trade socket closed', event.code, event.reason);
    if (socket === ws) setTimeout(connect, 5000);
  };
}

// Waxpeer sends times as ISO strings or as Unix seconds.
const parseTime = value => (/^\d+$/.test(String(value)) ? Number(value) * 1000 : Date.parse(value));
const reply = (ws, messageId, data) => messageId && ws.send(JSON.stringify({ messageId, data }));

async function onMessage(ws, msg) {
  switch (msg.name) {
    case 'user_change':
      log('online:', msg.data.can_p2p);
      break;
    case 'send-trade':
      await sendTrade(ws, msg.messageId, msg.data);
      break;
    case 'cancelTrade':
      await cancelOffer(msg.data.trade_id);
      reply(ws, msg.messageId, { status: 200, value: 'cancelled' });
      break;
    case 'accept_withdraw':
      reply(ws, msg.messageId, { status: 400, value: 'this bot only sells', error: true });
      break;
    case 'disconnect': // the access token is about to run out
      await renewSteamSession();
      ws.close();
      break;
  }
}

async function sendTrade(ws, messageId, job) {
  const { waxid, json_tradeoffer: offerJson, tradelink } = job;
  const give = offerJson.me?.assets || [];
  const take = offerJson.them?.assets || [];
  const done = state[waxid];
  if (done?.offer_id) {
    reply(ws, messageId, { status: 200, value: { tradeofferid: done.offer_id } });
    return;
  }
  if (done?.sending) {
    // An earlier send had no clear answer. Steam may have made that offer, so never send a second one.
    reply(ws, messageId, { status: 409, value: 'an earlier send for this sale had no answer', error: true });
    return;
  }
  if (!give.length || take.length) {
    reply(ws, messageId, { status: 400, value: 'a sale only gives items', error: true });
    log('refused a job that is not a plain sale:', waxid);
    return;
  }
  if (parseTime(job.send_until) - (job.now ? parseTime(job.now) : Date.now()) < 60_000) {
    reply(ws, messageId, { status: 400, value: 'too late to send', error: true });
    return;
  }

  state[waxid] = { sending: true };
  saveState();
  const offer = offers.createOffer(tradelink);
  offer.addMyItems(give.map(({ appid, contextid, assetid, amount }) => ({ appid, contextid, assetid, amount })));
  if (job.tradeoffermessage) offer.setMessage(job.tradeoffermessage);
  let status;
  try {
    status = await promisify(offer.send.bind(offer))();
  } catch (err) {
    // Timeout (16), ServiceUnavailable (20) and network errors leave it open whether Steam made the offer.
    const refused = (err.eresult && ![16, 20].includes(err.eresult)) || /not logged in/i.test(err.message);
    if (refused) delete state[waxid]; // no offer exists, a later job may try again
    saveState();
    if (/not logged in/i.test(err.message)) renewSteamSession().catch(e => log('Steam session renewal failed:', e.message));
    reply(ws, messageId, { status: 502, value: err.message, error: true });
    log('Steam did not send the offer for', waxid + ':', err.message);
    return;
  }
  state[waxid] = { offer_id: offer.id };
  saveState();
  reply(ws, messageId, { status: 200, value: { tradeofferid: offer.id } });
  log('sent offer', offer.id, 'for sale', waxid);
  await reportOffer(waxid, offer.id, status === 'pending');
}

// Tell Waxpeer the offer id before confirming. Confirm only if Waxpeer took it.
async function reportOffer(waxid, offerId, needsConfirmation) {
  for (let attempt = 0; attempt < 5; attempt++) {
    const r = await api('POST', '/v1/steam-trade', { waxid, tradeid: offerId }).catch(err => ({ msg: err.message }));
    if (r.success) {
      if (needsConfirmation) await confirmOffer(offerId);
      return;
    }
    if (/already have created offer/i.test(r.msg || '')) {
      log('Waxpeer holds another offer for', waxid + ': cancelling', offerId);
      await cancelOffer(offerId);
      return;
    }
    log('Waxpeer did not take offer', offerId + ':', r.msg);
    await sleep(3000);
  }
  log('offer', offerId, 'stays unconfirmed: Waxpeer never took it');
}

async function confirmOffer(offerId) {
  for (let attempt = 0; attempt < 3; attempt++) {
    try {
      await promisify(community.acceptConfirmationForObject.bind(community))(MAFILE.identity_secret, offerId);
      log('confirmed offer', offerId);
      return;
    } catch (err) {
      log('confirmation of', offerId, 'failed:', err.message);
      await sleep(5000);
    }
  }
  log('confirm offer', offerId, 'in the Steam app before the deadline');
}

async function cancelOffer(offerId) {
  const offer = await promisify(offers.getOffer.bind(offers))(String(offerId));
  await promisify(offer.cancel.bind(offer))();
  log('cancelled offer', offerId);
}

async function main() {
  const user = await api('GET', '/v1/user');
  if (!user.success) throw new Error(`/v1/user: ${user.msg}`);
  me = user.user;
  await signIn();
  await renewSteamSession();
  connect();
  for (let minute = 1; ; minute++) {
    await sleep(60_000);
    if (accessExpires - Date.now() < RENEW_BEFORE_SEC * 1000) {
      await renewSteamSession().catch(err => log('Steam session renewal failed:', err.message));
      socket?.close(); // reconnect with the new token
    } else if (minute % 60 === 0) {
      await sendSteamToken().catch(err => log('steam-token:', err.message));
    }
  }
}

main().catch(err => {
  console.error(err.message);
  process.exit(1);
});
