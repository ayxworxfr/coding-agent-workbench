#!/usr/bin/env python3
"""Fetch hot topics, ask an LLM for a short readable brief, and push it to Feishu.

Stdlib only. Designed to be run by a scheduler (workbench scheduled shell task)
or manually with --dry-run / --send.
"""
import argparse
import concurrent.futures
import datetime
import json
import os
import sqlite3
import sys
import time
import urllib.request
from pathlib import Path

UA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/120 Safari/537.36"
NOW = datetime.datetime.now(datetime.timezone(datetime.timedelta(hours=8)))
DAY = NOW.strftime("%Y-%m-%d")
WEEKDAYS = "一二三四五六日"
DATE_LABEL = f"{NOW.month}月{NOW.day}日 周{WEEKDAYS[NOW.weekday()]}"

EDITORIAL_PROMPT = """你是每天早起给用户写简报的新闻编辑。读者是普通上班族，通勤时在手机上看；目标是不点开链接也能明白发生了什么、为什么值得知道。

任务：从候选里挑 5-8 条今天最值得知道的事，每条写成「标题 + 事情说明 + 简评」，长度适中、简洁克制。
筛选标准：
- 优先影响面大、和普通人生活或工作相关的具体事件；
- 同一个事件只留一条；
- 跳过：时政要闻、领导人活动、会议、官方表态、明星八卦、猎奇或暴力细节、未经证实的传闻、广告营销；
- 跳过 App 改名、门店调整这类琐碎小改动；
- 不要选只能靠悬念吸引点击的标题党话题；候选标题夸张时改写成平实说法；
- 宁缺毋滥，候选里确实不够 5 条时可以少写。

写法：
- title：平实概括事件，不超过 20 字，不用感叹号、问号或“震惊”“速看”之类夸张词；
- summary（事情说明）：用两三句人话讲清楚“发生了什么、这件事是什么”，让没听过的人也能理解来龙去脉；有摘要的候选用摘要里的事实，只有标题的候选可以结合公认常识补充背景，但不得编造候选里没有的具体数字、日期、人物言行或原因；不超过 90 字；
- comment（简评）：一句话说这件事的影响、看点或和普通人的关系，克制、不喊口号、不预测没有依据的结果；不超过 45 字；
- 不要在 summary 里出现“标题中”“未说明”之类的话；
- 每条都要有 summary 和 comment，不能只丢一个标题；
- 全部使用简体中文。

只输出 JSON，不要 Markdown 代码块，不要解释：
{{"headline":"一句话概括今天最值得关注的事（不超过 26 字）","picks":[{{"id":"候选编号","title":"标题","summary":"事情说明","comment":"简评"}}]}}
若没有值得看的，输出：{{"headline":"","picks":[]}}

好例子：
候选：
C1 | 综合 | 新华网 | 摘要 | 某地发布暴雨红色预警｜预计未来24小时降雨量将超过100毫米，部分路段可能积水
C2 | 财经 | 财经网 | 摘要 | 央行下调存款准备金率0.5个百分点｜释放长期资金约1万亿元
输出：
{{"headline":"南方多地暴雨预警，央行降准释放万亿资金","picks":[{{"id":"C1","title":"多地发布暴雨红色预警","summary":"气象部门预计未来24小时局地降雨量将超过100毫米，部分低洼路段可能出现积水。","comment":"强降雨集中在早晚通勤时段，出行尽量避开低洼和山区路段。"}},{{"id":"C2","title":"央行降准0.5个百分点","summary":"央行下调金融机构存款准备金率0.5个百分点，预计向市场释放长期资金约1万亿元。","comment":"银行可贷资金变多，对房贷利率和中小企业融资是偏宽松的信号。"}}]}}

坏例子（不要这样）：
- 只写一句“XX 冲上热搜”“XX 官宣”之类让人看了还不知道发生了什么的短句；
- 用“震惊！”“速看！”这类夸张词或悬念式标题；
- 编造候选里没有的具体数字、原因或影响；
- 选时政、明星八卦或广告。

日期：{day}（{date_label}）{focus}"""


def find_workbench_root():
    """Locate the workbench project root without relying on a fixed path."""
    env_root = os.environ.get("WORKBENCH_ROOT")
    if env_root and Path(env_root).is_dir():
        return Path(env_root).resolve()
    starts = [Path.cwd(), Path(__file__).resolve().parent]
    for start in starts:
        for parent in (start, *start.parents):
            if (parent / ".env").is_file() or (parent / "go.mod").is_file():
                return parent
    return Path.cwd()


def load_env():
    candidates = []
    explicit = os.environ.get("WORKBENCH_ENV")
    if explicit:
        candidates.append(Path(explicit))
    candidates += [
        find_workbench_root() / ".env",
        Path.cwd() / ".env",
        Path("/etc/workbench/env"),
    ]
    seen = set()
    for env_file in candidates:
        key_path = str(env_file)
        if key_path in seen:
            continue
        seen.add(key_path)
        if not env_file.is_file():
            continue
        try:
            lines = env_file.read_text(encoding="utf-8").splitlines()
        except OSError:
            continue
        for line in lines:
            line = line.strip()
            if not line or line.startswith("#") or "=" not in line:
                continue
            key, value = line.split("=", 1)
            key = key.strip()
            value = value.strip().strip('"').strip("'")
            if key and key not in os.environ:
                os.environ[key] = value
        break


def get_json(url, timeout=10):
    req = urllib.request.Request(url, headers={"User-Agent": UA})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.load(r)


def post_json(url, payload, headers=None, timeout=15):
    data = json.dumps(payload).encode()
    req = urllib.request.Request(url, data=data, method="POST")
    req.add_header("Content-Type", "application/json; charset=utf-8")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    with urllib.request.urlopen(req, timeout=timeout) as r:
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
                        out.append({"title": word, "url": (item.get("url") or "").strip(), "intro": ""})
    return out


def toutiao_hot():
    d = get_json("https://www.toutiao.com/hot-event/hot-board/?origin=toutiao_pc")
    return [
        {"title": (i.get("Title") or "").strip(), "url": (i.get("Url") or "").strip(), "intro": ""}
        for i in d.get("data", [])
        if i.get("Title")
    ]


def sina_recent(lid, limit=4):
    """Recent Sina roll items with short intros, used as richer LLM context."""
    d = get_json(f"https://feed.mix.sina.com.cn/api/roll/get?pageid=153&lid={lid}&num=10&page=1")
    cutoff = time.time() - 3 * 86400
    out = []
    for i in d.get("result", {}).get("data", []):
        try:
            ts = int(i.get("ctime") or 0)
        except (TypeError, ValueError):
            ts = 0
        if ts and ts < cutoff:
            continue
        title = " ".join((i.get("title") or "").split())
        intro = " ".join((i.get("intro") or "").split())[:160]
        if title:
            out.append({"title": title, "url": (i.get("url") or "").strip(), "intro": intro})
        if len(out) >= limit:
            break
    return out


def dedupe(items, limit=5):
    seen, out = set(), []
    for x in items:
        title = " ".join((x.get("title") or "").split())
        if not title or title in seen:
            continue
        seen.add(title)
        out.append(dict(x, title=title))
        if len(out) >= limit:
            break
    return out


def collect_candidates():
    def safe(label, fn):
        try:
            return fn()
        except Exception as e:
            print(f"daily-brief: {label} failed: {e}", file=sys.stderr)
            return []

    # Fetch sources concurrently so one slow endpoint doesn't stall the 6am push.
    with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
        f_baidu = pool.submit(safe, "baidu realtime", lambda: dedupe(baidu_tab("realtime"), 8))
        f_toutiao = pool.submit(safe, "toutiao", lambda: dedupe(toutiao_hot(), 8))
        f_sina_gen_a = pool.submit(safe, "sina general roll", lambda: sina_recent(2509, 4))
        f_sina_gen_b = pool.submit(safe, "sina tech roll", lambda: sina_recent(2515, 4))
        f_baidu_fin = pool.submit(safe, "baidu finance", lambda: dedupe(baidu_tab("finance"), 8))
        f_sina_fin = pool.submit(safe, "sina finance roll", lambda: sina_recent(2516, 8))
        baidu = f_baidu.result()
        toutiao = f_toutiao.result()
        sina_gen = f_sina_gen_a.result() + f_sina_gen_b.result()
        baidu_fin = f_baidu_fin.result()
        sina_fin = f_sina_fin.result()

    candidates = []
    if baidu:
        general, general_source = baidu, "百度热搜"
    elif toutiao:
        general, general_source = toutiao, "头条热榜"
    else:
        general, general_source = [], ""
    for x in general:
        candidates.append(dict(x, category="综合", source=general_source))
    for x in sina_gen:
        candidates.append(dict(x, category="综合", source="新浪新闻"))

    if baidu_fin:
        finance, finance_source = baidu_fin, "百度财经"
    elif sina_fin:
        finance, finance_source = dedupe(sina_fin, 8), "新浪财经"
    else:
        finance, finance_source = [], ""
    for x in finance:
        candidates.append(dict(x, category="财经", source=finance_source))
    for x in sina_fin[:4]:
        candidates.append(dict(x, category="财经", source="新浪财经"))

    seen, out = set(), []
    for c in candidates:
        if c["title"] in seen:
            continue
        seen.add(c["title"])
        out.append(c)
    return out


def llm_brief(candidates, focus="", model=None, limit=8):
    key = os.environ.get("DEEPSEEK_API_KEY", "").strip()
    if not key or not candidates:
        return None
    model = model or os.environ.get("HOT_NEWS_MODEL", "deepseek-chat")
    lines = []
    for idx, c in enumerate(candidates, 1):
        mode = "摘要" if c.get("intro") else "仅标题"
        line = f"C{idx} | {c['category']} | {c['source']} | {mode} | {c['title']}"
        if c.get("intro"):
            line += f"｜{c['intro']}"
        lines.append(line)
    focus_line = f"\n本次特别关注：{focus}。\n" if focus else "\n"
    prompt = EDITORIAL_PROMPT.format(
        day=DAY, date_label=DATE_LABEL, focus=focus_line.rstrip("\n")
    ) + f"\n本次选 {min(5, limit)}-{limit} 条。\n候选：\n" + "\n".join(lines)
    payload = {
        "model": model,
        "messages": [{"role": "user", "content": prompt}],
        "temperature": 0.2,
        "max_tokens": 3000,
        "stream": False,
    }
    req = urllib.request.Request(
        "https://api.deepseek.com/chat/completions",
        data=json.dumps(payload).encode(),
        headers={
            "Content-Type": "application/json",
            "Authorization": f"Bearer {key}",
        },
    )
    with urllib.request.urlopen(req, timeout=40) as r:
        d = json.load(r)
    content = (d.get("choices") or [{}])[0].get("message", {}).get("content", "").strip()
    if content.startswith("```"):
        content = content.strip("`").strip()
        if content.startswith("json"):
            content = content[4:].strip()
    start, end = content.find("{"), content.rfind("}")
    if start < 0 or end <= start:
        raise ValueError("model returned no JSON object")
    return json.loads(content[start:end + 1])


def normalize(data, candidates, limit=8):
    if not isinstance(data, dict):
        return None
    picks, seen = [], set()
    for p in data.get("picks") or []:
        if not isinstance(p, dict):
            continue
        try:
            idx = int(str(p.get("id", "")).lstrip("Cc"))
        except ValueError:
            continue
        if idx < 1 or idx > len(candidates) or idx in seen:
            continue
        c = candidates[idx - 1]
        title = " ".join(str(p.get("title") or "").split())
        summary = " ".join(str(p.get("summary") or "").split())
        comment = " ".join(str(p.get("comment") or "").split())
        if not title or not summary:
            continue
        picks.append({
            "category": c["category"],
            "source": c["source"],
            "title": title[:60],
            "summary": summary[:240],
            "comment": comment[:160],
            "url": c.get("url") or "",
        })
        seen.add(idx)
        if len(picks) >= limit:
            break
    if not picks:
        return None
    headline = " ".join(str(data.get("headline") or "").split())[:60]
    return {"headline": headline, "picks": picks}


def raw_brief(candidates):
    general = [c["title"] for c in candidates if c["category"] == "综合"][:5]
    finance = [c["title"] for c in candidates if c["category"] == "财经"][:5]
    sources = []
    for c in candidates:
        if c["source"] and c["source"] not in sources:
            sources.append(c["source"])
    lines = [f"📰 每日热点 · {DAY}"]
    if general:
        lines += ["", "🔥 综合热点"]
        lines += [f"{i}. {t}" for i, t in enumerate(general, 1)]
    if finance:
        lines += ["", "💹 财经要闻"]
        lines += [f"{i}. {t}" for i, t in enumerate(finance, 1)]
    if sources:
        lines += ["", "来源：" + " / ".join(sources[:3])]
    return "\n".join(lines)


def build_text(brief):
    general = [p for p in brief["picks"] if p["category"] == "综合"]
    finance = [p for p in brief["picks"] if p["category"] == "财经"]
    lines = [f"📰 每日热点 · {DAY}"]
    if brief.get("headline"):
        lines += ["", "📌 " + brief["headline"]]
    for label, items in (("🔥 综合热点", general), ("💹 财经要闻", finance)):
        if not items:
            continue
        lines += ["", label]
        for i, it in enumerate(items, 1):
            lines.append(f"{i}. {it['title']}")
            lines.append(f"   事情：{it['summary']}")
            if it.get("comment"):
                lines.append(f"   简评：{it['comment']}（{it['source']}）")
            else:
                lines.append(f"   （{it['source']}）")
    sources = []
    for p in brief["picks"]:
        if p["source"] and p["source"] not in sources:
            sources.append(p["source"])
    lines += ["", "来源：" + " / ".join(sources)]
    return "\n".join(lines)


def build_post_content(brief):
    """Feishu rich-text (post) payload with bold titles and source links."""
    content = []
    if brief.get("headline"):
        content.append([{"tag": "text", "text": "今日看点", "style": ["bold"]}])
        content.append([{"tag": "text", "text": brief["headline"]}])

    for category, label in (("综合", "🔥 综合热点"), ("财经", "💹 财经要闻")):
        items = [p for p in brief["picks"] if p["category"] == category]
        if not items:
            continue
        content.append([{"tag": "text", "text": label, "style": ["bold"]}])
        for i, it in enumerate(items, 1):
            line = [
                {"tag": "text", "text": f"{i}. "},
                {"tag": "text", "text": it["title"], "style": ["bold"]},
            ]
            if it.get("url"):
                line.append({"tag": "a", "text": " 原文", "href": it["url"]})
            content.append(line)
            content.append([{"tag": "text", "text": f"事情：{it['summary']}"}])
            if it.get("comment"):
                content.append([{"tag": "text", "text": f"简评：{it['comment']}（{it['source']}）"}])
            else:
                content.append([{"tag": "text", "text": f"（{it['source']}）"}])

    sources = []
    for p in brief["picks"]:
        if p["source"] and p["source"] not in sources:
            sources.append(p["source"])
    content.append([{"tag": "text", "text": "来源：" + " / ".join(sources)}])
    return {
        "zh_cn": {
            "title": f"每日热点 · {DATE_LABEL}",
            "content": content,
        }
    }


def resolve_chat_id(args):
    for value in (args.chat_id, os.environ.get("HOT_NEWS_CHAT_ID"),
                  os.environ.get("DAILY_BRIEF_CHAT_ID"),
                  os.environ.get("WEATHER_CHAT_ID"), os.environ.get("FEISHU_CHAT_ID")):
        if value:
            return value
    root = find_workbench_root()
    dbs = []
    for candidate in (args.db, os.environ.get("WORKBENCH_DB"),
                      str(root / "data" / "workbench.db"),
                      str(Path.cwd() / "data" / "workbench.db")):
        if candidate and candidate not in dbs:
            dbs.append(candidate)
    for db in dbs:
        if not Path(db).is_file():
            continue
        try:
            con = sqlite3.connect(db)
            row = con.execute(
                "select chat_id from sessions where platform='feishu' and chat_id<>'' "
                "order by updated_at desc limit 1"
            ).fetchone()
            con.close()
            if row and row[0]:
                return row[0]
        except sqlite3.Error:
            continue
    return ""


def send_feishu(chat_id, text, post_content):
    app_id = os.environ.get("FEISHU_APP_ID")
    app_secret = os.environ.get("FEISHU_APP_SECRET")
    if not app_id or not app_secret:
        raise SystemExit("daily-brief: FEISHU_APP_ID / FEISHU_APP_SECRET missing")
    tok = post_json(
        "https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal",
        {"app_id": app_id, "app_secret": app_secret},
    ).get("tenant_access_token")
    if not tok:
        raise SystemExit("daily-brief: tenant_access_token request failed")
    auth = {"Authorization": f"Bearer {tok}"}
    res = None
    if post_content:
        res = post_json(
            "https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=chat_id",
            {"receive_id": chat_id, "msg_type": "post",
             "content": json.dumps(post_content, ensure_ascii=False)},
            auth,
        )
        if res.get("code") != 0:
            print(f'daily-brief: post send failed code={res.get("code")} '
                  f'msg={res.get("msg")}, falling back to text', file=sys.stderr)
            res = None
    if not res:
        res = post_json(
            "https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=chat_id",
            {"receive_id": chat_id, "msg_type": "text",
             "content": json.dumps({"text": text}, ensure_ascii=False)},
            auth,
        )
    if res.get("code") != 0:
        raise SystemExit(f'daily-brief: send failed code={res.get("code")} msg={res.get("msg")}')


def main():
    parser = argparse.ArgumentParser(description="Daily hot-topic brief with Feishu delivery.")
    parser.add_argument("--send", action="store_true", help="actually send to Feishu")
    parser.add_argument("--dry-run", action="store_true", help="preview only (default)")
    parser.add_argument("--plain", action="store_true", help="force plain text message, no post")
    parser.add_argument("--raw", action="store_true", help="skip LLM, use raw hot titles")
    parser.add_argument("--json", action="store_true", help="print brief JSON only")
    parser.add_argument("--limit", type=int, default=8, help="max picks (default 8)")
    parser.add_argument("--focus", default="", help="extra focus for the editor prompt")
    parser.add_argument("--model", default="", help="override LLM model")
    parser.add_argument("--chat-id", default="", help="Feishu chat_id override")
    parser.add_argument("--db", default="", help="workbench SQLite DB for chat_id lookup")
    args = parser.parse_args()

    load_env()
    candidates = collect_candidates()
    if not candidates:
        raise SystemExit("daily-brief: no hot topics fetched")

    brief = None
    if not args.raw:
        try:
            brief = normalize(llm_brief(candidates, args.focus, args.model or None, args.limit),
                              candidates, args.limit)
            if brief:
                print("daily-brief: brief generated by model", file=sys.stderr)
        except Exception as e:
            print(f"daily-brief: model brief failed: {e}", file=sys.stderr)

    if brief:
        text = build_text(brief)
        post_content = None if args.plain else build_post_content(brief)
    else:
        brief = {"headline": "", "picks": []}
        text = raw_brief(candidates)
        post_content = None

    if args.json:
        print(json.dumps(brief, ensure_ascii=False, indent=2))
        return

    chat_id = resolve_chat_id(args)
    sending = args.send and not args.dry_run
    if sending and not chat_id:
        raise SystemExit("daily-brief: no Feishu chat_id found (set HOT_NEWS_CHAT_ID or --chat-id)")

    print(text)
    if post_content and not args.plain:
        print("\n--- feishu post payload ---", file=sys.stderr)
        print(json.dumps(post_content, ensure_ascii=False, indent=2), file=sys.stderr)
    if not sending:
        print("daily-brief: dry run, not sent", file=sys.stderr)
        return

    send_feishu(chat_id, text, post_content)
    print(f"daily-brief: sent to {chat_id}", file=sys.stderr)


if __name__ == "__main__":
    main()
