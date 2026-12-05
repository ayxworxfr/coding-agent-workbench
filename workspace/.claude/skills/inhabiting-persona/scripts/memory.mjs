// 记忆库：增删查、每周合并、统计。
// 数据源头是 entries.jsonl（只追加），daybook/*.md 是给人看和给 grep 用的视图。
import fs from 'node:fs';
import path from 'node:path';
import {
  MEMORY_DIR, ENTRIES, ensureDirs, appendJsonl, readJsonl, writeJson, readJson,
  hash, nowIso, tokenize, jaccard, recall, loadEntries, argOf, flag,
} from './lib.mjs';

const KINDS = new Set(['fact', 'goal', 'event', 'quote']);

const die = (code, message) => { console.error(JSON.stringify({ ok: false, error: { code, message } })); process.exit(1); };

function parseTags(raw) {
  if (!raw || raw === true) return [];
  return String(raw).split(/[,，]/).map(s => s.trim()).filter(Boolean).slice(0, 8);
}

function cmdAdd(argv) {
  const text = String(argOf(argv, 'text', '') || '').trim();
  if (!text) die('memory.text', '需要 --text');
  if (text.length > 400) die('memory.text.long', '单条记忆不超过 400 字；长内容先拆成事实');
  const kind = String(argOf(argv, 'kind', 'fact'));
  if (!KINDS.has(kind)) die('memory.kind', `kind 只接受 ${[...KINDS].join('/')}`);
  const tags = parseTags(argOf(argv, 'tags'));
  const source = String(argOf(argv, 'source', 'session') || 'session');
  const h = hash(`${kind}:${text.replace(/\s+/g, '')}`);
  const existing = loadEntries().find(e => e.hash === h);
  if (existing) {
    console.log(JSON.stringify({ ok: true, duplicate: true, id: existing.id, at: existing.at }));
    return;
  }
  const row = { id: `${kind}:${h.slice(0, 10)}`, kind, text, tags, source, at: nowIso(), hash: h };
  ensureDirs(MEMORY_DIR);
  appendJsonl(ENTRIES, row);
  console.log(JSON.stringify({ ok: true, duplicate: false, ...row }));
}

function cmdRecall(argv) {
  const query = String(argOf(argv, 'query', '') || '');
  if (!query) die('memory.query', '需要 --query');
  const limit = Number(argOf(argv, 'limit', 6)) || 6;
  const kind = argOf(argv, 'kind');
  const rows = recall(query, limit, { kind: kind && kind !== true ? String(kind) : null });
  const out = rows.map(r => ({ id: r.id, kind: r.kind, at: r.at, tags: r.tags, text: r.text, score: Number(r.score.toFixed(3)) }));
  if (flag(argv, 'text')) {
    for (const r of out) console.log(`- [${r.kind}] ${r.at.slice(0, 10)} ${r.text}`);
  } else {
    console.log(JSON.stringify({ ok: true, query, count: out.length, note: '分数只表示排序，不是事实依据', items: out }, null, 2));
  }
}

function cmdStats(argv) {
  const entries = loadEntries();
  const byKind = {};
  for (const e of entries) byKind[e.kind] = (byKind[e.kind] || 0) + 1;
  const tags = {};
  for (const e of entries) for (const t of e.tags || []) tags[t] = (tags[t] || 0) + 1;
  const fileLines = (() => { try { return fs.readFileSync(ENTRIES, 'utf8').split('\n').filter(Boolean).length; } catch { return 0; } })();
  const warnings = [];
  if (fileLines > 500) warnings.push('条目超过 500，先跑 consolidate');
  if (byKind.goal && entries.filter(e => e.kind === 'goal').length > 12) warnings.push('开放目标超过 12 条，挑出最想推进的三条，其余归档');
  const out = {
    ok: true, total: entries.length, fileLines, byKind,
    newest: entries.length ? entries[entries.length - 1].at : null,
    oldest: entries.length ? entries[0].at : null,
    topTags: Object.entries(tags).sort((a, b) => b[1] - a[1]).slice(0, 8),
    warnings,
  };
  console.log(JSON.stringify(out, null, 2));
}

function daybookMarkdown(entries, month) {
  const byDay = new Map();
  for (const e of entries) {
    const day = e.at.slice(0, 10);
    if (!byDay.has(day)) byDay.set(day, []);
    byDay.get(day).push(e);
  }
  const lines = [`# ${month} 日志`, '', '> 由 memory.mjs consolidate 生成；不要手改，改 entries.jsonl。', ''];
  for (const day of [...byDay.keys()].sort()) {
    lines.push(`## ${day}`);
    for (const e of byDay.get(day)) {
      const tags = (e.tags || []).length ? ` _${e.tags.join(' / ')}_` : '';
      lines.push(`- **${e.kind}** ${e.text}${tags}`);
    }
    lines.push('');
  }
  return lines.join('\n');
}

function cmdConsolidate(argv) {
  const maxAgeDays = Number(argOf(argv, 'days', 60)) || 60;
  const entries = loadEntries();
  const cutoff = Date.now() - maxAgeDays * 86400000;
  const merged = [];
  const keep = [];
  for (const e of entries) {
    const twin = keep.find(k => k.kind === e.kind && jaccard(tokenize(k.text), tokenize(e.text)) >= 0.85);
    if (twin) {
      twin.tags = [...new Set([...(twin.tags || []), ...(e.tags || [])])];
      merged.push({ id: e.id, into: twin.id });
      continue;
    }
    keep.push({ ...e });
  }
  const archived = keep.filter(e => Date.parse(e.at) < cutoff);
  const live = keep.filter(e => Date.parse(e.at) >= cutoff);
  ensureDirs(MEMORY_DIR, path.join(MEMORY_DIR, 'archive'), path.join(MEMORY_DIR, 'daybook'));

  if (archived.length) {
    const byMonth = new Map();
    for (const e of archived) {
      const m = e.at.slice(0, 7);
      if (!byMonth.has(m)) byMonth.set(m, []);
      byMonth.get(m).push(e);
    }
    for (const [m, rows] of byMonth) {
      const file = path.join(MEMORY_DIR, 'archive', `entries-${m}.jsonl`);
      fs.appendFileSync(file, rows.map(r => JSON.stringify(stripTerms(r))).join('\n') + '\n', 'utf8');
    }
  }

  const now = nowIso();
  fs.writeFileSync(ENTRIES, live.map(e => JSON.stringify({ ...stripTerms(e), terms: undefined })).join('\n') + (live.length ? '\n' : ''), 'utf8');

  const months = new Set(live.map(e => e.at.slice(0, 7)));
  const daybooks = [];
  for (const m of months) {
    const rows = live.filter(e => e.at.slice(0, 7) === m);
    const file = path.join(MEMORY_DIR, 'daybook', `${m}.md`);
    fs.writeFileSync(file, daybookMarkdown(rows, m), 'utf8');
    daybooks.push({ month: m, lines: readLines(file) });
  }
  console.log(JSON.stringify({ ok: true, at: now, before: entries.length, after: live.length, merged, archived: archived.length, daybooks, maxAgeDays }, null, 2));
}

const stripTerms = ({ terms, terms_ignored, ...rest }) => rest;
const readLines = (file) => { try { return fs.readFileSync(file, 'utf8').split('\n').length; } catch { return 0; } };

function cmdForget(argv) {
  const id = argOf(argv, 'id');
  if (!id || id === true) die('memory.id', '需要 --id（先用 recall 取到）');
  const entries = loadEntries();
  const live = entries.filter(e => e.id !== id);
  if (live.length === entries.length) die('memory.id.unknown', `没有 ${id}`);
  fs.writeFileSync(ENTRIES, live.map(e => JSON.stringify({ ...stripTerms(e) })).join('\n') + (live.length ? '\n' : ''), 'utf8');
  console.log(JSON.stringify({ ok: true, removed: id, left: live.length }));
}

function cmdWarm(argv) {
  // 首次使用：把 assets/memory-template 复制到记忆目录，不覆盖已有文件。
  const tplDir = path.join(path.dirname(new URL(import.meta.url).pathname), '..', 'assets', 'memory-template');
  ensureDirs(MEMORY_DIR);
  const destDir = path.join(MEMORY_DIR, 'templates');
  fs.mkdirSync(destDir, { recursive: true });
  const created = [];
  for (const name of fs.readdirSync(tplDir)) {
    const dest = path.join(destDir, name);
    if (fs.existsSync(dest)) continue;
    fs.copyFileSync(path.join(tplDir, name), dest);
    created.push(`templates/${name}`);
  }
  fs.mkdirSync(path.join(MEMORY_DIR, 'daybook'), { recursive: true });
  if (!fs.existsSync(ENTRIES)) fs.writeFileSync(ENTRIES, '', 'utf8');
  console.log(JSON.stringify({ ok: true, memoryDir: MEMORY_DIR, created }));
}

const [cmd = 'stats', ...argv] = process.argv.slice(2);
const table = { add: cmdAdd, recall: cmdRecall, stats: cmdStats, consolidate: cmdConsolidate, forget: cmdForget, warm: cmdWarm };
if (!table[cmd]) die('memory.command', `未知命令 ${cmd}；可用 ${Object.keys(table).join(' / ')}`);
table[cmd](argv);
