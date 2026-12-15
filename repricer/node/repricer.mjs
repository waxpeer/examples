// Waxpeer CS2 repricer: keeps each of your listings one cent under the cheapest other listing, never below its floor.
//
// WAXPEER_API_KEY=... node repricer.mjs            # dry run: logs the price changes, changes nothing
// WAXPEER_API_KEY=... DRY_RUN=0 node repricer.mjs  # changes prices for real
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

const API_URL = process.env.WAXPEER_API_URL || 'https://api.waxpeer.com';
const API_KEY = process.env.WAXPEER_API_KEY || '';
const DRY_RUN = process.env.DRY_RUN !== '0';

const GAME = 'csgo';
const UNDERCUT_USD = 0.01; // how far under the cheapest other listing to go
const MAX_DROP = 0.10; // never more than 10% below the price a listing had when the bot first saw it
const FLOORS_USD = { // optional: never below this price, by item name
  // 'AK-47 | Redline (Field-Tested)': 30,
};
const CHECK_EVERY_SEC = 150; // a listing's price can change twice per 120 seconds
const STATE_FILE = 'repricer-state.json'; // remembers each listing's floor across restarts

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

async function myListings() {
  const data = await api('GET', '/v1/list-items-steam', { game: GAME });
  if (!data.success) throw new Error(`/v1/list-items-steam: ${data.msg}`);
  return (data.items || []).map(it => ({ ...it, item_id: String(it.item_id) }));
}

// Cheapest listing of each name that is not one of yours.
async function cheapestOthers(names, mine) {
  const cheapest = new Map();
  for (let i = 0; i < names.length; i += 50) {
    const data = await api('GET', '/v1/search-items-by-name', { game: GAME, names: names.slice(i, i + 50) });
    for (const it of data.items || []) {
      if (mine.has(String(it.item_id))) continue;
      if (!cheapest.has(it.name) || it.price < cheapest.get(it.name)) cheapest.set(it.name, it.price);
    }
  }
  return cheapest;
}

function loadFloors() {
  return existsSync(STATE_FILE) ? JSON.parse(readFileSync(STATE_FILE, 'utf8')) : {};
}

function targetPrice(listing, floor, other) {
  if (other === undefined) return listing.price; // nobody else sells it: keep the price
  return Math.max(other - toUnits(UNDERCUT_USD), floor);
}

async function cycle(floors) {
  // Doppler phases share one name but not one price. Raising an escrow listing takes more penalty reserve from your balance.
  const listings = (await myListings()).filter(l => !l.escrow && !l.name.includes('Doppler'));
  const listed = new Set(listings.map(l => l.item_id));
  for (const id of Object.keys(floors)) {
    if (!listed.has(id)) delete floors[id];
  }
  for (const l of listings) {
    // Rounded up to a whole cent.
    floors[l.item_id] ??= Math.max(Math.ceil(l.price * (1 - MAX_DROP) / 10) * 10, toUnits(FLOORS_USD[l.name] || 0), 10);
  }
  writeFileSync(STATE_FILE, JSON.stringify(floors, null, 2));
  if (!listings.length) return log('no listings');

  const others = await cheapestOthers([...new Set(listings.map(l => l.name))], listed);
  const changes = [];
  for (const l of listings) {
    const target = targetPrice(l, floors[l.item_id], others.get(l.name));
    if (target === l.price) continue;
    const why = others.has(l.name) ? `cheapest other ${usd(others.get(l.name))}, floor ${usd(floors[l.item_id])}` : '';
    log(`${l.name}: ${usd(l.price)} -> ${usd(target)} (${why})`);
    changes.push({ item_id: l.item_id, price: target });
  }
  if (DRY_RUN || !changes.length) return;

  for (let i = 0; i < changes.length; i += 50) {
    const res = await api('POST', '/v1/edit-items', { game: GAME }, { items: changes.slice(i, i + 50) });
    for (const f of res.failed || []) {
      // "item not found": sold, in a trade, or paused while you are offline.
      log(`not changed ${f.item_id}: ${f.msg}${f.msBeforeNext ? ` (retry in ${Math.ceil(f.msBeforeNext / 1000)} s)` : ''}`);
    }
    log(`changed ${(res.updated || []).length} prices`);
  }
}

async function main() {
  if (!API_KEY) throw new Error('Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)');
  log(`dry run: ${DRY_RUN}`);
  const floors = loadFloors();
  for (;;) {
    try {
      await cycle(floors);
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
