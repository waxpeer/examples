// Waxpeer CS2 buy-order bot: keeps one buy order per item one price step above the best other order, within your price range.
//
// WAXPEER_API_KEY=... node buy-orders.mjs            # dry run: logs what it would place or change, changes nothing
// WAXPEER_API_KEY=... DRY_RUN=0 node buy-orders.mjs  # places and changes orders for real
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

const API_URL = process.env.WAXPEER_API_URL || 'https://api.waxpeer.com';
const API_KEY = process.env.WAXPEER_API_KEY || '';
const DRY_RUN = process.env.DRY_RUN !== '0';

const GAME = 'csgo';
// One order per item. minPrice: where to start when nobody else bids. maxPrice: never bid above it. Prices in USD.
const TARGETS = [
  { name: 'Spectrum 2 Case', minPrice: 1.80, maxPrice: 2.10, amount: 5 },
  { name: 'AK-47 | Slate (Field-Tested)', minPrice: 3.00, maxPrice: 3.50, amount: 2 },
];
const CHECK_EVERY_SEC = 60;
const STATE_FILE = 'buy-orders-state.json'; // the order the bot placed for each item

const log = (...args) => console.log(new Date().toISOString(), ...args);
const usd = units => `$${(units / 1000).toFixed(2)}`;
const toUnits = dollars => Math.round(dollars * 1000);

async function api(method, path, params = {}, body) {
  const url = new URL(API_URL + path);
  for (const [key, value] of Object.entries(params)) {
    for (const v of [value].flat()) url.searchParams.append(key, v);
  }
  url.searchParams.set('api', API_KEY);
  for (let attempt = 0; attempt < 5; attempt++) {
    const res = await fetch(url, {
      method,
      headers: body ? { 'Content-Type': 'application/json' } : {},
      body: body ? JSON.stringify(body) : undefined,
      signal: AbortSignal.timeout(30_000),
    });
    if (res.status === 429) {
      await sleep(Number(res.headers.get('retry-after') || 10) * 1000);
      continue;
    }
    if (!res.ok) throw new Error(`${path}: HTTP ${res.status}`);
    return await res.json();
  }
  throw new Error(`${path}: still rate limited`);
}

// An order price must be a multiple of this step.
function step(price) {
  if (price < 5000) return 10;
  if (price < 10000) return 50;
  if (price < 100000) return 100;
  if (price < 500000) return 1000;
  if (price < 1000000) return 5000;
  return 10000;
}

const roundDown = price => price - (price % step(price));

function targetPrice(target, bestOther) {
  const min = toUnits(target.minPrice);
  const max = roundDown(toUnits(target.maxPrice));
  const wanted = bestOther === undefined ? min : bestOther + step(bestOther);
  return Math.min(roundDown(Math.max(wanted, min)), max);
}

async function myOrders() {
  const orders = [];
  for (let skip = 0; ; skip += 100) {
    const data = await api('GET', '/v2/buy-orders', { own: 1, game: GAME, skip });
    if (!data.success) throw new Error(`/v2/buy-orders: ${data.msg}`);
    orders.push(...data.orders);
    if (data.orders.length < 100) return orders;
  }
}

// The highest order of this item that is not yours. Orders with filters buy only some copies, so they are left out.
async function bestOtherOrder(name, mine) {
  const data = await api('GET', '/v2/buy-orders', { name, game: GAME });
  if (!data.success) throw new Error(`/v2/buy-orders: ${data.msg}`);
  return data.orders.find(o => !mine.has(o.id) && !o.filters)?.price;
}

async function whyClosed(orderId) {
  const data = await api('GET', '/v2/buy-order-history', { game: GAME, limit: 100 });
  const events = (data.history || []).filter(e => e.order_id === orderId);
  if (!events.length) return 'closed';
  const filled = events.filter(e => e.kind === 'filled').length;
  const cancel = events.find(e => e.kind === 'cancelled');
  return `${filled} bought${cancel ? `, cancelled: ${cancel.reason}` : ''}`;
}

function loadState() {
  return existsSync(STATE_FILE) ? JSON.parse(readFileSync(STATE_FILE, 'utf8')) : {};
}

async function cycle(state) {
  const orders = await myOrders();
  const byId = new Map(orders.map(o => [o.id, o]));
  const mine = new Set(byId.keys());

  for (const target of TARGETS) {
    const placed = state[target.name];
    if (placed?.done) continue;
    let order = placed && byId.get(placed.id);
    if (placed && !order) {
      // Filled, cancelled for lack of balance, or removed by hand: the bot does not place it again.
      log(`${target.name}: order ${placed.id} is closed (${await whyClosed(placed.id)})`);
      state[target.name] = { ...placed, done: true };
      continue;
    }
    // An order you placed by hand for this item is taken over.
    order ??= orders.find(o => o.name === target.name && !o.filters);

    const bestOther = await bestOtherOrder(target.name, mine);
    const price = targetPrice(target, bestOther);
    const why = `best other order ${bestOther === undefined ? 'none' : usd(bestOther)}, range ${usd(toUnits(target.minPrice))}-${usd(toUnits(target.maxPrice))}`;

    if (!order) {
      log(`${target.name}: place ${target.amount} at ${usd(price)} (${why})`);
      if (DRY_RUN) continue;
      const res = await api('POST', '/v2/create-buy-order', {}, { name: target.name, game: GAME, price, amount: target.amount });
      if (!res.success) {
        log(`${target.name}: not placed: ${res.code} ${res.msg}`);
        continue;
      }
      state[target.name] = { id: res.order.id };
    }
    else if (order.price !== price) {
      log(`${target.name}: ${usd(order.price)} -> ${usd(price)}, ${order.filled}/${order.amount} bought (${why})`);
      state[target.name] = { id: order.id };
      if (DRY_RUN) continue;
      const res = await api('POST', '/v2/edit-buy-order', {}, { id: order.id, price, amount: order.amount });
      if (!res.success) log(`${target.name}: not changed: ${res.code} ${res.msg}`);
    }
    else {
      state[target.name] = { id: order.id };
    }
  }
  writeFileSync(STATE_FILE, JSON.stringify(state, null, 2));
}

async function main() {
  if (!API_KEY) throw new Error('Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)');
  log(`dry run: ${DRY_RUN}`);
  const state = loadState();
  for (;;) {
    try {
      await cycle(state);
    }
    catch (err) {
      log('cycle failed:', err.message);
    }
    await sleep(CHECK_EVERY_SEC * 1000);
  }
}

main().catch((err) => {
  log(err.message);
  process.exit(1);
});
