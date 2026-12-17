#!/usr/bin/env bash
# Send the daily hot topics brief to the Feishu chat that owns the workbench session.
# Used by an OpenCode automation (shell action); does not involve the model or the kernel.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DB="${WORKBENCH_DB:-$ROOT/data/workbench.db}"

# shellcheck disable=SC1091
set -a; . "$ROOT/.env"; set +a

CHAT_ID="${HOT_NEWS_CHAT_ID:-${WEATHER_CHAT_ID:-}}"
if [ -z "$CHAT_ID" ]; then
  CHAT_ID="$(python3 - "$DB" <<'PY'
import sqlite3, sys
try:
    con = sqlite3.connect(sys.argv[1])
    row = con.execute(
        "select chat_id from sessions where platform='feishu' and chat_id<>'' "
        "order by updated_at desc limit 1"
    ).fetchone()
    print(row[0] if row else "")
except Exception:
    print("")
PY
)"
fi
if [ -z "$CHAT_ID" ]; then
  echo "hot-news-notify: no feishu chat_id found" >&2
  exit 1
fi

DRY_RUN="${HOT_NEWS_DRY_RUN:-0}" python3 - "$CHAT_ID" <<'PY'
import json, os, sys, urllib.request

chat_id = sys.argv[1]
app_id = os.environ["FEISHU_APP_ID"]
app_secret = os.environ["FEISHU_APP_SECRET"]
UA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/120 Safari/537.36"


def get_json(url, timeout=15):
    req = urllib.request.Request(url, headers={"User-Agent": UA})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.load(r)


def post(url, payload, headers=None):
    data = json.dumps(payload).encode()
    req = urllib.request.Request(url, data=data, method="POST")
    req.add_header("Content-Type", "application/json; charset=utf-8")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    with urllib.request.urlopen(req, timeout=15) as r:
        return json.load(r)


def baidu_tab(tab):
    d = get_json(f"https://top.baidu.com/api/board?platform=wise&tab={tab}")
    cards = d.get("data", {}).get("cards", [])
    out = []
    for card in cards:
        for block in card.get("content") or []:
            if not isinstance(block, dict):
                continue
            for item in block.get("content") or []:
                if isinstance(item, dict):
                    word = (item.get("word") or item.get("query") or "").strip()
                    if word:
                        out.append(word)
    return out


def toutiao_hot():
    d = get_json("https://www.toutiao.com/hot-event/hot-board/?origin=toutiao_pc")
    return [(i.get("Title") or "").strip() for i in d.get("data", []) if i.get("Title")]


def sina_finance():
    d = get_json("https://feed.mix.sina.com.cn/api/roll/get?pageid=153&lid=2516&num=10&page=1")
    return [(i.get("title") or "").strip() for i in d.get("result", {}).get("data", []) if i.get("title")]


def dedupe(items, limit=5):
    seen, out = set(), []
    for x in items:
        x = " ".join(x.split())
        if not x or x in seen:
            continue
        seen.add(x)
        out.append(x)
        if len(out) >= limit:
            break
    return out


sources = []
try:
    general = dedupe(baidu_tab("realtime"), 5)
    if general:
        sources.append("百度热搜")
except Exception as e:
    general = []
    print(f"hot-news-notify: baidu realtime failed: {e}", file=sys.stderr)
if not general:
    try:
        general = dedupe(toutiao_hot(), 5)
        if general:
            sources.append("头条热榜")
    except Exception as e:
        print(f"hot-news-notify: toutiao failed: {e}", file=sys.stderr)

try:
    finance = dedupe(baidu_tab("finance"), 7)
    if finance:
        sources.append("百度财经")
except Exception as e:
    finance = []
    print(f"hot-news-notify: baidu finance failed: {e}", file=sys.stderr)
if not finance:
    try:
        finance = dedupe(sina_finance(), 5)
        if finance:
            sources.append("新浪财经")
    except Exception as e:
        print(f"hot-news-notify: sina finance failed: {e}", file=sys.stderr)

if general and finance:
    seen = set(general)
    finance = [x for x in finance if x not in seen][:5]

if not general and not finance:
    raise SystemExit("hot-news-notify: no hot topics fetched")

import datetime
day = datetime.datetime.now(datetime.timezone(datetime.timedelta(hours=8))).strftime("%Y-%m-%d")
lines = [f"📰 每日热点 · {day}"]
if general:
    lines.append("")
    lines.append("🔥 全网热点")
    lines += [f"{i}. {t}" for i, t in enumerate(general, 1)]
if finance:
    lines.append("")
    lines.append("💹 财经要闻")
    lines += [f"{i}. {t}" for i, t in enumerate(finance, 1)]
if sources:
    lines.append("")
    lines.append("来源：" + " / ".join(sources))
text = "\n".join(lines)

print(text)
if os.environ.get("HOT_NEWS_DRY_RUN") == "1":
    print("hot-news-notify: dry run, not sent")
    raise SystemExit(0)

tok = post(
    "https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal",
    {"app_id": app_id, "app_secret": app_secret},
).get("tenant_access_token")
if not tok:
    raise SystemExit("hot-news-notify: tenant_access_token request failed")

res = post(
    "https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=chat_id",
    {"receive_id": chat_id, "msg_type": "text",
     "content": json.dumps({"text": text}, ensure_ascii=False)},
    {"Authorization": f"Bearer {tok}"},
)
if res.get("code") != 0:
    raise SystemExit(f'hot-news-notify: send failed code={res.get("code")} msg={res.get("msg")}')
print(f"hot-news-notify: sent to {chat_id}")
PY
