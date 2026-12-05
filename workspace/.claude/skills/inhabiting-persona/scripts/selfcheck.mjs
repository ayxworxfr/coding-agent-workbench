// 目的时钟：到点了，该不该开口？只回答这一个问题，不生成内容。
// 判定顺序：夜间静默 → 冷却 → 最小间隔 → 连续沉默 → 未推进的目的 → 否则沉默。
import {
  readJson, writeJson, STATE_FILE, RULES_FILE, loadEntries, minutesSince,
  inQuietHours, nowIso, argOf, flag,
} from './lib.mjs';

const rules = readJson(RULES_FILE, null);
if (!rules) {
  console.error(JSON.stringify({ ok: false, error: { code: 'selfcheck.rules', message: `规则表读不到：${RULES_FILE}` } }));
  process.exit(1);
}

const argv = process.argv.slice(2);
const nowRaw = argOf(argv, 'now');
const now = nowRaw && nowRaw !== true ? new Date(String(nowRaw)) : new Date();
if (Number.isNaN(now.getTime())) {
  console.error(JSON.stringify({ ok: false, error: { code: 'selfcheck.now', message: '--now 需要 ISO 时间' } }));
  process.exit(1);
}
const state = readJson(STATE_FILE, {}) || {};

const openGoals = loadEntries()
  .filter(e => e.kind === 'goal' && !(e.tags || []).some(t => ['done', 'closed', 'abandoned'].includes(String(t).toLowerCase())))
  .sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
const goalRows = openGoals.slice(0, 5).map(e => ({
  id: e.id, text: e.text, ageHours: Math.round((now.getTime() - Date.parse(e.at)) / 3600000),
}));

const quiet = inQuietHours(now, rules.quietHours);
const elapsed = minutesSince(state.lastSpokeAt, now.getTime());
const cooling = state.cooldownUntil ? Date.parse(state.cooldownUntil) > now.getTime() : false;
const streak = Number(state.silentStreak || 0);

let speak = false, urgency = 0, reason = '';
if (quiet) { reason = `静默时段（${rules.quietHours.from}–${rules.quietHours.to}）`; }
else if (cooling) { reason = `冷却中，到 ${state.cooldownUntil} 再说`; }
else if (elapsed < rules.minIntervalMinutes) { reason = `刚说过（${Math.round(elapsed)} 分钟前）`; }
else if (streak >= rules.silentStreakLimit) { reason = `连续 ${streak} 次没话说，进入冷却`; }
else {
  const stale = goalRows.filter(g => g.ageHours >= 12);
  if (stale.length) {
    const worst = stale.sort((a, b) => b.ageHours - a.ageHours)[0];
    urgency = worst.ageHours >= 48 ? 3 : 2;
    speak = true;
    reason = `目的「${worst.text.slice(0, 24)}」${worst.ageHours} 小时没推进`;
  } else if (goalRows.length) {
    urgency = 1;
    speak = false;
    reason = '有目的但还没到该打扰的程度';
  } else {
    urgency = 0;
    speak = false;
    reason = '没有待推进的目的';
  }
}

const seed = speak
  ? (goalRows.find(g => g.ageHours >= 12)?.text || null)
  : null;

if (flag(argv, 'mark-check')) {
  writeJson(STATE_FILE, { ...state, lastCheckAt: nowIso() });
}
if (flag(argv, 'mark-spoke')) {
  writeJson(STATE_FILE, { ...state, lastSpokeAt: nowIso(), lastCheckAt: nowIso(), silentStreak: 0, cooldownUntil: null });
}
if (flag(argv, 'mark-silent')) {
  const nextStreak = streak + 1;
  const cooldownUntil = nextStreak >= rules.silentStreakLimit
    ? new Date(now.getTime() + rules.cooldownHours * 3600000).toISOString()
    : state.cooldownUntil ?? null;
  writeJson(STATE_FILE, { ...state, lastCheckAt: nowIso(), silentStreak: nextStreak, cooldownUntil });
}

console.log(JSON.stringify({
  ok: true, at: now.toISOString(), speak, urgency, reason, seed,
  quiet, cooling, elapsedMinutes: Number.isFinite(elapsed) ? Math.round(elapsed) : null,
  silentStreak: streak, openGoals: goalRows,
}, null, 2));
