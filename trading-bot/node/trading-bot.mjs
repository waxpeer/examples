// Waxpeer CS2 trading bot: watch new listings, buy the ones priced well below the market.
//
// npm install socket.io-client
// WAXPEER_API_KEY=... node trading-bot.mjs            # dry run: logs deals, buys nothing
// WAXPEER_API_KEY=... DRY_RUN=0 node trading-bot.mjs  # buys for real
import { randomUUID } from 'node:crypto';
import { setTimeout as sleep } from 'node:timers/promises';
import { io } from 'socket.io-client';

const API_URL = process.env.WAXPEER_API_URL || 'https://api.waxpeer.com';
const API_KEY = process.env.WAXPEER_API_KEY || '';
const DRY_RUN = process.env.DRY_RUN !== '0';

const GAME = 'csgo';
const MIN_DISCOUNT = 0.15; // listing must be at least 15% below the cheapest other listing
const MIN_PROFIT_USD = 1; // expected profit after the sell fee
const MIN_LISTINGS = 20; // skip illiquid names
const MAX_PRICE_USD = 100; // most the bot pays for one item
const DAILY_BUDGET_USD = 300; // most the bot spends per day
const PRICES_REFRESH_SEC = 120;

const log = (...args) => console.log(new Date().toISOString(), ...args);
const usd = units => `$${(units / 1000).toFixed(2)}`;
const toUnits = dollars => Math.round(dollars * 1000);

class Waxpeer {
  constructor(apiKey) {
    this.apiKey = apiKey;
  }

  async get(path, params = {}) {
    const url = new URL(API_URL + path);
    for (const [key, value] of Object.entries(params)) {
      for (const v of [value].flat()) url.searchParams.append(key, v);
    }
    if (this.apiKey) url.searchParams.set('api', this.apiKey);
    for (let attempt = 0; attempt < 5; attempt++) {
      const res = await fetch(url, { signal: AbortSignal.timeout(20_000) });
      if (res.status === 429) {
        await sleep(Number(res.headers.get('retry-after') || 5) * 1000);
        continue;
      }
      if (!res.ok) throw new Error(`${path}: HTTP ${res.status}`);
      return await res.json();
    }
    throw new Error(`${path}: still rate limited`);
  }

  async user() {
    const data = await this.get('/v1/user');
    if (!data.success) throw new Error(`/v1/user: ${data.msg}`);
    return data.user;
  }

  async prices() {
    const data = await this.get('/v1/prices', { game: GAME });
    return new Map(data.items.map(row => [row.name, row]));
  }

  async checkAvailability(itemId) {
    const data = await this.get('/v1/check-availability', { item_id: itemId });
    return (data.items || []).find(row => String(row.item_id) === itemId);
  }

  async buy(params) {
    try {
      return await this.get('/v1/buy-one-p2p', params);
    }
    catch (err) {
      if (err.name !== 'TimeoutError') throw err;
      // Same project_id: if the first request went through, this one is refused and charges nothing.
      return await this.get('/v1/buy-one-p2p', params);
    }
  }

  async trades(projectIds) {
    const rows = [];
    for (let i = 0; i < projectIds.length; i += 100) {
      const data = await this.get('/v1/check-many-project-id', { id: projectIds.slice(i, i + 100) });
      rows.push(...(data.trades || []));
    }
    return rows;
  }
}

class Bot {
  prices = new Map();
  pricesAt = 0;
  candidates = [];
  pending = new Map();
  spentToday = 0;
  day = new Date().toDateString();

  constructor(api) {
    this.api = api;
  }

  async init() {
    const me = await this.api.user();
    const link = URL.canParse(me.tradelink || '') ? new URL(me.tradelink).searchParams : new URLSearchParams();
    this.partner = link.get('partner');
    this.token = link.get('token');
    if (!this.partner || !this.token) throw new Error('Set your Steam trade link on waxpeer.com first');
    this.sellFee = Number(me.sell_fees || 0.95);
    log(`balance ${usd(me.wallet)}, dry run: ${DRY_RUN}`);
    await this.refreshPrices();
  }

  async refreshPrices() {
    if (Date.now() - this.pricesAt < PRICES_REFRESH_SEC * 1000) return;
    this.prices = await this.api.prices();
    this.pricesAt = Date.now();
    log(`loaded prices for ${this.prices.size} names`);
  }

  isDeal(item) {
    // "hold" listings are still under a Steam trade lock, "manual" ones take up to 12 hours.
    if (item.game !== GAME || !['instant', 'regular'].includes(item.delivery)) return null;
    const ref = this.prices.get(item.name);
    if (!ref || ref.count < MIN_LISTINGS || item.price > toUnits(MAX_PRICE_USD)) return null;
    const market = ref.min; // cheapest listing at the last refresh; swap in another market's price here
    if (item.price > market * (1 - MIN_DISCOUNT)) return null;
    const profit = market * this.sellFee - item.price;
    if (profit < toUnits(MIN_PROFIT_USD)) return null;
    return { market, profit };
  }

  onListing(item) {
    // Runs for every feed event, so only cheap checks here.
    if (this.candidates.length < 1000 && this.isDeal(item)) this.candidates.push(item);
  }

  async tryBuy(item) {
    const deal = this.isDeal(item);
    if (!deal) return;
    const itemId = String(item.item_id);
    const price = item.price;
    const today = new Date().toDateString();
    if (today !== this.day) {
      this.day = today;
      this.spentToday = 0;
    }
    if (this.spentToday + price > toUnits(DAILY_BUDGET_USD)) {
      log(`daily budget reached, skip ${item.name}`);
      return;
    }

    const live = await this.api.checkAvailability(itemId);
    if (!live?.selling || live.unlock_at || live.price > price) return;
    log(`DEAL ${item.name} for ${usd(price)} (market ${usd(deal.market)}, expected profit ${usd(deal.profit)})`);
    if (DRY_RUN) return;

    // Count the money and remember the project_id before calling: if the call dies on a
    // timeout, the purchase may still have gone through, and tracking will find it.
    const projectId = `bot-${randomUUID().replaceAll('-', '').slice(0, 24)}`;
    this.spentToday += price;
    this.pending.set(projectId, item.name);
    const res = await this.api.buy({
      item_id: itemId,
      price,
      partner: this.partner,
      token: this.token,
      project_id: projectId,
    });
    if (res.success) {
      log(`bought ${item.name} for ${usd(res.price ?? price)}, purchase id ${res.id}`);
    }
    else if (!res.msg?.includes('already exists')) {
      this.spentToday -= price;
      this.pending.delete(projectId);
      log(`not bought ${item.name}: ${res.msg}`);
    }
  }

  async trackTrades() {
    if (!this.pending.size) return;
    for (const t of await this.api.trades([...this.pending.keys()])) {
      if (!t.done) continue;
      const name = this.pending.get(t.project_id) ?? t.name;
      this.pending.delete(t.project_id);
      if (t.status === 5) log(`completed: ${name} (Steam trade ${t.trade_id})`);
      else log(`cancelled: ${name} (${t.reason})`);
    }
  }

  async run() {
    let lastTrack = 0;
    while (true) {
      try {
        await this.refreshPrices();
        if (Date.now() - lastTrack > 30_000) {
          await this.trackTrades();
          lastTrack = Date.now();
        }
        const item = this.candidates.shift();
        if (item) await this.tryBuy(item);
        else await sleep(50);
      }
      catch (err) {
        log('worker error:', err);
        await sleep(5000);
      }
    }
  }
}

if (!API_KEY) {
  console.error('Set WAXPEER_API_KEY (waxpeer.com > Profile > Security)');
  process.exit(1);
}

const bot = new Bot(new Waxpeer(API_KEY));
await bot.init();

const socket = io('https://waxpeer.com', { transports: ['websocket'] });
socket.on('connect', () => {
  socket.emit('sub', { name: GAME });
  log(`listening for new ${GAME} listings`);
});
socket.on('new', item => bot.onListing(item));
socket.on('update', item => bot.onListing(item)); // price drops arrive as updates

await bot.run();
