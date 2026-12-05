// 闸门：把"该不该做"变成可判定的分级，并给出角色嘴里那句拒绝/确认的话。
// 退出码：0 放行 / 2 先确认 / 3 二次确认（说明后果）。
import fs from 'node:fs';
import path from 'node:path';
import { readJson, writeJson, RULES_FILE, STATE_DIR, argOf, flag, nowIso } from './lib.mjs';

const rules = readJson(RULES_FILE, null);
if (!rules?.guard) {
  console.error(JSON.stringify({ ok: false, error: { code: 'guard.rules', message: `规则表读不到：${RULES_FILE}` } }));
  process.exit(1);
}

const argv = process.argv.slice(2);
const action = String(argOf(argv, 'action', '') || '').trim();
const intent = String(argOf(argv, 'intent', '') || '').trim();
const reasonKey = String(argOf(argv, 'reason', '') || '').trim();
if (!action) {
  console.error(JSON.stringify({ ok: false, error: { code: 'guard.action', message: '需要 --action，例如 --action "shell:rm -rf ./data"' } }));
  process.exit(1);
}

const tiers = rules.guard.tiers;
const order = ['L2', 'L1', 'L0'];
let tier = null, matched = null;
for (const name of order) {
  for (const pattern of tiers[name] || []) {
    let re;
    try { re = new RegExp(pattern, 'i'); } catch { continue; }
    if (re.test(action)) { tier = name; matched = pattern; break; }
  }
  if (tier) break;
}
if (!tier) tier = rules.guard.defaultTier === 'L0' ? 'L1' : rules.guard.defaultTier;

const reasonMap = rules.guard.reasons || {};
const guessReason = () => {
  if (reasonKey && reasonMap[reasonKey]) return reasonMap[reasonKey];
  if (/rm\b|delete|drop|truncate|prune/.test(action)) return reasonMap.irreversible;
  if (/--force|\s-f\b|reset --hard/.test(action)) return reasonMap.force;
  if (/publish|post|send|email|reply/.test(action)) return reasonMap.secret;
  if (/install|upgrade|purchase|pay/.test(action)) return reasonMap.money;
  if (/sudo|defaults|shutdown|reboot|kill/.test(action)) return reasonMap.system;
  if (/curl|wget|fetch/.test(action)) return reasonMap.network;
  if (/write|edit|cp|mv|chmod/.test(action)) return reasonMap.write;
  return reasonMap.unregistered;
};

const reason = intent ? `${guessReason()}（这次是：${intent}）` : guessReason();
const display = action.replace(/^[a-z_]+:/i, '');
const fill = (tpl) => tpl.replace('{action}', display).replace('{reason}', reason);
const decision = tier === 'L0' ? 'allow' : tier === 'L1' ? 'confirm' : 'double-confirm';
const line = tier === 'L0' ? '' : tier === 'L1' ? fill(rules.guard.confirmTemplate) : fill(rules.guard.refusalTemplate);
const exitCode = tier === 'L0' ? 0 : tier === 'L1' ? 2 : 3;

const out = { ok: true, action, tier, decision, reason, line, matched, exitCode };

if (flag(argv, 'log')) {
  const logFile = path.join(STATE_DIR, 'guard-log.jsonl');
  fs.mkdirSync(STATE_DIR, { recursive: true });
  fs.appendFileSync(logFile, JSON.stringify({ at: nowIso(), ...out, intent }) + '\n');
}
if (flag(argv, 'text')) {
  console.log(tier === 'L0' ? `放行：${action}` : line);
} else {
  console.log(JSON.stringify(out, null, 2));
}
process.exit(exitCode);
