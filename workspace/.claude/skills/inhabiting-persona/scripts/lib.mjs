// 共用底座：路径、原子写、JSONL、分词、打分、静默时段。
// 零依赖，只跑 node 标准库。
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
export const SKILL_DIR = path.resolve(HERE, '..');
// 数据（记忆、状态）写在外部，默认在系统数据目录；人格卡随 skill 一起走。
export const ROOT = process.env.PERSONA_HOME
  || path.join(os.homedir(), '.local', 'share', 'inhabiting-persona');
export const MEMORY_DIR = process.env.PERSONA_MEMORY || path.join(ROOT, 'memory');
export const STATE_DIR = process.env.PERSONA_STATE || path.join(ROOT, 'state');
export const CARD_PATH = process.env.PERSONA_CARD
  || path.join(SKILL_DIR, 'assets', 'persona-card.md');
export const CARD_TEMPLATE = path.join(SKILL_DIR, 'assets', 'persona-card.template.md');
export const ENTRIES = path.join(MEMORY_DIR, 'entries.jsonl');
export const STATE_FILE = path.join(STATE_DIR, 'state.json');
export const RULES_FILE = path.join(path.dirname(new URL(import.meta.url).pathname), 'rules.json');

export const ensureDirs = (...dirs) => dirs.forEach(d => fs.mkdirSync(d, { recursive: true }));

export function readJson(file, fallback = null) {
  try { return JSON.parse(fs.readFileSync(file, 'utf8')); } catch { return fallback; }
}

export function writeJson(file, data) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, `${JSON.stringify(data, null, 2)}\n`, 'utf8');
  fs.renameSync(tmp, file);
  return data;
}

export function readText(file, fallback = '') {
  try { return fs.readFileSync(file, 'utf8'); } catch { return fallback; }
}

export function appendJsonl(file, row) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.appendFileSync(file, `${JSON.stringify(row)}\n`, 'utf8');
}

export function readJsonl(file) {
  const text = readText(file, '');
  const rows = [];
  for (const line of text.split('\n')) {
    if (!line.trim()) continue;
    try { rows.push(JSON.parse(line)); } catch { /* 跳过坏行，不静默改数据 */ }
  }
  return rows;
}

export const hash = (s) => crypto.createHash('sha256').update(String(s)).digest('hex');
export const nowIso = () => new Date().toISOString();

/** 中日韩按二元组切，拉丁按词切；两者都保留数字。 */
export function tokenize(text) {
  const s = String(text || '').toLowerCase();
  const out = [];
  for (const run of s.match(/[\u3400-\u9fff]+|[a-z0-9_]+/g) || []) {
    if (/^[a-z0-9_]+$/.test(run)) { if (run.length > 1) out.push(run); continue; }
    if (run.length === 1) { out.push(run); continue; }
    for (let i = 0; i < run.length - 1; i++) out.push(run.slice(i, i + 2));
  }
  return out;
}

export const jaccard = (a, b) => {
  const A = new Set(a), B = new Set(b);
  if (!A.size || !B.size) return 0;
  let hit = 0;
  for (const x of A) if (B.has(x)) hit++;
  return hit / (A.size + B.size - hit);
};

const HALF_LIFE_DAYS = 21;
export const recency = (at, now = Date.now()) => {
  const age = Math.max(0, now - Date.parse(at)) / 86400000;
  return Math.pow(0.5, age / HALF_LIFE_DAYS);
};

const KIND_WEIGHT = { goal: 1.35, person: 1.2, fact: 1.1, episode: 1, note: 0.95 };

/** 分数只做排序信号，不是可信度证据——调用方必须照原样说明。 */
export function scoreEntry(entry, queryTokens, now = Date.now()) {
  const entryTokens = entry.terms || tokenize(entry.text);
  const set = new Set(entryTokens);
  let hit = 0;
  for (const t of queryTokens) if (set.has(t)) hit++;
  const keyword = queryTokens.length ? hit / Math.sqrt(queryTokens.length) : 0;
  const tags = Array.isArray(entry.tags) ? entry.tags : [];
  const tagHit = tags.some(t => queryTokens.includes(String(t).toLowerCase())) ? 1 : 0;
  const kind = KIND_WEIGHT[entry.kind] ?? 1;
  return { score: 2 * keyword + 1.2 * tagHit + 0.6 * recency(entry.at, now) + 0.2 * kind, relevant: hit > 0 || tagHit > 0 };
}

export function loadEntries() {
  return readJsonl(ENTRIES).map(e => ({ ...e, terms: e.terms || tokenize(`${e.text} ${(e.tags || []).join(' ')}`) }));
}

export function recall(query, limit = 6, { kind = null, now = Date.now(), minScore = 0.18 } = {}) {
  const tokens = tokenize(query);
  return loadEntries()
    .filter(e => !kind || e.kind === kind)
    .map(e => ({ ...e, ...scoreEntry(e, tokens, now) }))
    .filter(e => e.relevant && e.score >= minScore)
    .sort((a, b) => b.score - a.score)
    .slice(0, limit);
}

/** 'HH:MM' → 当天的分钟数；24:00 记作 1440。 */
export function clockMinutes(hhmm) {
  const m = /^(\d{1,2}):(\d{2})$/.exec(String(hhmm ?? '').trim());
  if (!m) return null;
  const h = Number(m[1]), min = Number(m[2]);
  if (h > 24 || min > 59) return null;
  return Math.min(h * 60 + min, 1440);
}

export function inQuietHours(date, quiet) {
  const from = clockMinutes(quiet?.from ?? '24:00');
  const to = clockMinutes(quiet?.to ?? '08:00');
  const at = date.getHours() * 60 + date.getMinutes();
  if (from === to) return false;
  return from > to ? (at >= from || at < to) : (at >= from && at < to);
}

export const minutesSince = (iso, now = Date.now()) => iso ? (now - Date.parse(iso)) / 60000 : Infinity;

export function argOf(argv, name, fallback = null) {
  const i = argv.indexOf(`--${name}`);
  if (i === -1) return fallback;
  const next = argv[i + 1];
  return next && !next.startsWith('--') ? next : true;
}

export const flag = (argv, name) => argv.includes(`--${name}`);
