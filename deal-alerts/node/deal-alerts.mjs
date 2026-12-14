// Waxpeer CS2 deal alerts: watch new listings and price drops, send the matching ones to Telegram or Discord.
//
// npm install socket.io-client
// node deal-alerts.mjs                                           # prints alerts
// TELEGRAM_BOT_TOKEN=... TELEGRAM_CHAT_ID=... node deal-alerts.mjs
// DISCORD_WEBHOOK_URL=... node deal-alerts.mjs
import { setTimeout as sleep } from 'node:timers/promises';
import { io } from 'socket.io-client';

const API_URL = 'https://api.waxpeer.com';
const SITE_URL = 'https://waxpeer.com';
const TELEGRAM_API_URL = process.env.TELEGRAM_API_URL || 'https://api.telegram.org';
const TELEGRAM_BOT_TOKEN = process.env.TELEGRAM_BOT_TOKEN || '';
const TELEGRAM_CHAT_ID = process.env.TELEGRAM_CHAT_ID || '';
const DISCORD_WEBHOOK_URL = process.env.DISCORD_WEBHOOK_URL || '';

const GAME = 'csgo';
// A listing is sent when it matches any rule. Every field is optional; prices in USD.
const RULES = [
  { label: 'Low-float Redline', name: 'AK-47 | Redline (Field-Tested)', maxFloat: 0.16, maxPrice: 40 },
  { label: 'Kato 14 sticker', sticker: 'Katowice 2014' },
  { label: '25% below market', minDiscount: 0.25, minListings: 20, minPrice: 5 },
];
const PRICES_REFRESH_SEC = 120;
const SEND_INTERVAL_SEC = 3; // Telegram allows 20 messages a minute in a group
const QUEUE_LIMIT = 50; // alerts beyond this are dropped, not delayed

const log = (...args) => console.log(new Date().toISOString(), ...args);
const usd = units => `$${(units / 1000).toFixed(2)}`;
const toUnits = dollars => Math.round(dollars * 1000);
const slug = name => name.replace(/[^a-zA-Z0-9]+/g, '-').replace(/^-|-$/g, '').toLowerCase();

let prices = new Map();
const alerted = new Map(); // item_id -> price of the last alert
const outbox = [];
let dropped = 0;

async function refreshPrices() {
  const res = await fetch(`${API_URL}/v1/prices?game=${GAME}`, { signal: AbortSignal.timeout(30_000) });
  if (!res.ok) throw new Error(`/v1/prices: HTTP ${res.status}`);
  const data = await res.json();
  prices = new Map(data.items.map(row => [row.name, row]));
  log(`loaded prices for ${prices.size} names`);
}

function matches(rule, item) {
  const ref = prices.get(item.name);
  if (rule.name && !item.name.toLowerCase().includes(rule.name.toLowerCase())) return false;
  if (rule.maxPrice != null && item.price > toUnits(rule.maxPrice)) return false;
  if (rule.minPrice != null && item.price < toUnits(rule.minPrice)) return false;
  if (rule.maxFloat != null && !(item.float > 0 && item.float <= rule.maxFloat)) return false;
  if (rule.phase && !(item.phase || '').toLowerCase().includes(rule.phase.toLowerCase())) return false;
  if (rule.sticker && !(item.sticker_names || []).some(s => s.toLowerCase().includes(rule.sticker.toLowerCase()))) return false;
  if (rule.minDiscount != null) {
    if (!ref || ref.count < (rule.minListings || 1)) return false;
    if (item.price > ref.min * (1 - rule.minDiscount)) return false;
  }
  return true;
}

function format(rule, item) {
  const ref = prices.get(item.name);
  const lines = [`${rule.label}: ${item.name}`];
  let price = usd(item.price);
  if (ref?.min > item.price) price += `, ${Math.round((1 - item.price / ref.min) * 100)}% below the cheapest listing (${usd(ref.min)})`;
  lines.push(price);
  const details = [];
  if (item.float > 0) details.push(`float ${item.float.toFixed(4)}`);
  if (item.phase) details.push(item.phase);
  if (item.sticker_names?.length) details.push(item.sticker_names.map(s => s.replace(/^Sticker \| /, '')).join(', '));
  details.push(`delivery: ${item.delivery}`);
  lines.push(details.join(' · '));
  lines.push(`${SITE_URL}/${slug(item.name)}/item?id=${item.item_id}`);
  return lines.join('\n');
}

function onListing(item) {
  // Runs for every feed event, so only cheap checks here.
  if (item.game !== GAME || !item.name || !item.price) return;
  const last = alerted.get(item.item_id);
  if (last !== undefined && item.price >= last) return;
  const rule = RULES.find(r => matches(r, item));
  if (!rule) return;
  alerted.set(item.item_id, item.price);
  if (alerted.size > 100_000) alerted.clear();
  if (outbox.length >= QUEUE_LIMIT) {
    dropped++;
    return;
  }
  outbox.push(format(rule, item));
}

async function post(url, body) {
  for (let attempt = 0; attempt < 3; attempt++) {
    const res = await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(20_000),
    });
    if (res.ok) return;
    const data = await res.json().catch(() => ({}));
    if (res.status !== 429) throw new Error(`HTTP ${res.status}: ${data.description || data.message || ''}`);
    // Telegram puts the wait in parameters.retry_after, Discord in retry_after.
    const wait = data.parameters?.retry_after ?? data.retry_after ?? 5;
    log(`rate limited, waiting ${wait} s`);
    await sleep(wait * 1000);
  }
  throw new Error('still rate limited');
}

async function send(text) {
  if (TELEGRAM_BOT_TOKEN && TELEGRAM_CHAT_ID) {
    await post(`${TELEGRAM_API_URL}/bot${TELEGRAM_BOT_TOKEN}/sendMessage`, { chat_id: TELEGRAM_CHAT_ID, text })
      .catch(err => log('Telegram:', err.message));
  }
  if (DISCORD_WEBHOOK_URL) {
    await post(DISCORD_WEBHOOK_URL, { content: text, allowed_mentions: { parse: [] } })
      .catch(err => log('Discord:', err.message));
  }
  if (!(TELEGRAM_BOT_TOKEN && TELEGRAM_CHAT_ID) && !DISCORD_WEBHOOK_URL) log(`ALERT\n${text}`);
}

async function sender() {
  for (;;) {
    const text = outbox.shift();
    if (text === undefined) {
      await sleep(500);
      continue;
    }
    await send(text);
    if (dropped) {
      log(`queue full, dropped ${dropped} alerts`);
      dropped = 0;
    }
    await sleep(SEND_INTERVAL_SEC * 1000);
  }
}

async function main() {
  await refreshPrices();
  setInterval(() => refreshPrices().catch(err => log('prices:', err.message)), PRICES_REFRESH_SEC * 1000);
  sender();

  const socket = io(SITE_URL, { transports: ['websocket'] });
  socket.on('connect', () => {
    socket.emit('sub', { name: GAME });
    log(`watching ${GAME} listings, ${RULES.length} rules`);
  });
  socket.on('new', onListing);
  socket.on('update', onListing);
  socket.on('removed', item => alerted.delete(item.item_id));
}

main().catch((err) => {
  log(err.message);
  process.exit(1);
});
