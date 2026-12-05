// 拼装器：人格卡 → 纪律 → 记忆 → 现场。顺序固定，不交给模型自由发挥。
import fs from 'node:fs';
import path from 'node:path';
import {
  CARD_PATH, CARD_TEMPLATE, recall, readText, argOf, flag, tokenize,
} from './lib.mjs';

const here = path.dirname(new URL(import.meta.url).pathname);
const argv = process.argv.slice(2);
const audience = String(argOf(argv, 'audience', 'private'));
if (!['private', 'group'].includes(audience)) {
  console.error(JSON.stringify({ ok: false, error: { code: 'persona.audience', message: '--audience 只接受 private / group' } }));
  process.exit(1);
}

const cardPath = String(argOf(argv, 'card', CARD_PATH));
const templatePath = CARD_TEMPLATE;
const card = readText(cardPath, '');
const usingTemplate = !card;
const cardText = usingTemplate ? readText(templatePath, '（人格卡缺失）') : card;

const voiceDoc = readText(path.join(here, '..', 'references', 'voice.md'), '');
const coreMatch = /<!-- core:start -->([\s\S]*?)<!-- core:end -->/.exec(voiceDoc);
const discipline = coreMatch ? coreMatch[1].trim() : '';

const audienceRule = audience === 'group'
  ? '【在场】群里。话再短一半，能被忽略就忽略，不抢话、不连发。'
  : '【在场】私聊。可以多一句关心，但不超过三句；对方明显在忙就收住。';

const system = [cardText, '', '---', '', audienceRule, '', discipline].filter(Boolean).join('\n');

const sceneText = String(argOf(argv, 'text', ''));
const query = String(argOf(argv, 'query', '') || '') || [sceneText].filter(Boolean).join(' ');
const memoryCount = Number(argOf(argv, 'memory', 3)) || 3;
const memories = query && memoryCount > 0 ? recall(query, memoryCount) : [];
const memoryBlock = memories.length
  ? ['【我记着的】', ...memories.map(m => `- ${m.at.slice(0, 10)} ${m.text}`)].join('\n')
  : '【我记着的】\n- （这一轮没有相关记忆，别假装记得）';

let scene = {};
const sceneRaw = argOf(argv, 'scene');
if (sceneRaw && sceneRaw !== true) {
  try { scene = JSON.parse(String(sceneRaw)); } catch {
    console.error(JSON.stringify({ ok: false, error: { code: 'persona.scene', message: '--scene 需要 JSON 字符串' } }));
    process.exit(1);
  }
}
const speaker = String(argOf(argv, 'speaker', scene.speaker ?? '主人'));
const channel = String(argOf(argv, 'channel', scene.channel ?? (audience === 'group' ? '群聊' : '私聊')));
const text = String(argOf(argv, 'text', scene.text ?? sceneText));
const lastTurn = String(argOf(argv, 'history', scene.history ?? ''));

const sceneBlock = [
  '【现在】',
  `- 时间：${scene.time ?? new Date().toISOString()}`,
  `- 场合：${channel}`,
  `- 说话的人：${speaker}`,
  lastTurn ? `- 刚才：${lastTurn}` : '',
  text ? `- 对方说：${text}` : '',
].filter(Boolean).join('\n');

const user = [memoryBlock, '', sceneBlock].join('\n');

const out = {
  ok: true,
  audience,
  card: { path: cardPath, chars: cardText.length, usingTemplate },
  memoryCount: memories.length,
  system,
  user,
};
if (flag(argv, 'format')) {
  process.stdout.write(`=== SYSTEM ===\n${system}\n\n=== USER ===\n${user}\n`);
} else {
  console.log(JSON.stringify(out, null, 2));
}
