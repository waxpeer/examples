// Waxpeer prices: export every item's price to CSV, or value a Steam inventory at Waxpeer and Steam prices.
//
// node prices.mjs                     # all CS2 prices -> prices.csv
// node prices.mjs 76561198000000000   # that account's CS2 inventory -> inventory.csv
// GAME=rust node prices.mjs ...       # csgo (default), dota2, tf2 or rust
import { writeFileSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

const API_URL = process.env.WAXPEER_API_URL || 'https://api.waxpeer.com';
const GAME = process.env.GAME || 'csgo';
const STEAM_APP = { csgo: 730, dota2: 570, tf2: 440, rust: 252490 };

const usd = units => (units == null ? '' : (units / 1000).toFixed(3));
const csvLine = values => values.map(v => (/[",\n]/.test(String(v)) ? `"${String(v).replaceAll('"', '""')}"` : v)).join(',');
const fail = message => {
  console.error(message);
  process.exit(1);
};

// Every item with at least one listing on Waxpeer: name -> {min, count, steam_price}. No API key needed.
async function waxpeerPrices() {
  const res = await fetch(`${API_URL}/v1/prices?game=${GAME}`, { signal: AbortSignal.timeout(60_000) });
  if (!res.ok) throw new Error(`/v1/prices: HTTP ${res.status}`);
  const { items } = await res.json();
  return new Map(items.map(row => [row.name, row]));
}

// Count the account's marketable items by name, from Steam's public inventory.
async function steamInventory(steamId) {
  const url = new URL(`https://steamcommunity.com/inventory/${steamId}/${STEAM_APP[GAME]}/2`);
  url.searchParams.set('l', 'english');
  url.searchParams.set('count', '2000');
  const counts = new Map();
  for (;;) {
    let res;
    for (const wait of [15, 30, 60, null]) { // Steam limits this endpoint per IP and answers 429 in bursts
      res = await fetch(url, { signal: AbortSignal.timeout(30_000) });
      if (res.status !== 429 || wait === null) break;
      console.log(`Steam rate limit, retrying in ${wait} s`);
      await sleep(wait * 1000);
    }
    if (res.status === 403) fail('Steam says the inventory is private: set it to public in the Steam privacy settings');
    if (res.status === 401) fail('Steam has no inventory for this game on that account: it has no items in it');
    if (res.status === 429) fail('Steam rate limit: try again in a few minutes');
    if (!res.ok) throw new Error(`Steam inventory: HTTP ${res.status}`);
    const page = (await res.json()) || {};
    const names = new Map();
    for (const d of page.descriptions || []) {
      if (d.marketable) names.set(`${d.classid}_${d.instanceid}`, d.market_hash_name);
    }
    for (const a of page.assets || []) {
      const name = names.get(`${a.classid}_${a.instanceid}`);
      if (name) counts.set(name, (counts.get(name) || 0) + Number(a.amount || 1));
    }
    if (!page.more_items) return counts;
    url.searchParams.set('start_assetid', page.last_assetid);
    await sleep(2000);
  }
}

function exportPrices(prices) {
  const lines = [csvLine(['name', 'waxpeer_min_usd', 'waxpeer_listings', 'steam_usd'])];
  for (const [name, p] of [...prices].sort(([a], [b]) => (a < b ? -1 : 1))) {
    lines.push(csvLine([name, usd(p.min), p.count, usd(p.steam_price || null)]));
  }
  writeFileSync('prices.csv', lines.join('\n') + '\n');
  console.log(`wrote ${prices.size} ${GAME} prices to prices.csv`);
}

async function valueInventory(steamId, prices) {
  const counts = await steamInventory(steamId);
  const rows = [];
  const unpriced = [];
  for (const [name, qty] of counts) {
    const p = prices.get(name);
    if (!p) { // nobody lists it on Waxpeer right now
      unpriced.push(name);
      continue;
    }
    const steam = p.steam_price || null;
    rows.push({ name, qty, min: p.min, listings: p.count, steam, value: p.min * qty, steamValue: steam ? steam * qty : null });
  }
  rows.sort((a, b) => b.value - a.value || (a.name < b.name ? -1 : 1));

  const lines = [csvLine(['name', 'qty', 'waxpeer_min_usd', 'waxpeer_listings', 'steam_usd', 'value_usd', 'steam_value_usd'])];
  for (const r of rows) {
    lines.push(csvLine([r.name, r.qty, usd(r.min), r.listings, usd(r.steam), usd(r.value), usd(r.steamValue)]));
  }
  for (const name of unpriced.sort()) lines.push(csvLine([name, counts.get(name), '', 0, '', '', '']));
  writeFileSync('inventory.csv', lines.join('\n') + '\n');

  for (const r of rows.slice(0, 10)) {
    console.log(`${String(r.qty).padStart(4)} x ${r.name.slice(0, 60).padEnd(60)} ${usd(r.value).padStart(10)}`);
  }
  const total = rows.reduce((sum, r) => sum + r.value, 0);
  const steamTotal = rows.reduce((sum, r) => sum + (r.steamValue || 0), 0);
  const items = [...counts.values()].reduce((sum, n) => sum + n, 0);
  console.log(`${items} marketable items, ${unpriced.length} names with no Waxpeer listing`);
  console.log(`value at the lowest Waxpeer price: $${usd(total)} (Steam: $${usd(steamTotal)}), full list in inventory.csv`);
}

const steamId = process.argv[2];
if (!(GAME in STEAM_APP)) fail(`GAME must be one of ${Object.keys(STEAM_APP).join(', ')}`);
if (steamId && !/^\d{17}$/.test(steamId)) fail('pass the 17-digit SteamID64, e.g. 76561198000000000');
const prices = await waxpeerPrices();
if (steamId) await valueInventory(steamId, prices);
else exportPrices(prices);
