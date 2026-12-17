#!/usr/bin/env bash
# Send the Beijing weather brief to the Feishu chat that owns the workbench session.
# Used by an automation (shell action); does not involve the model or the kernel.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DB="${WORKBENCH_DB:-$ROOT/data/workbench.db}"

# shellcheck disable=SC1091
set -a; . "$ROOT/.env"; set +a

CHAT_ID="${WEATHER_CHAT_ID:-}"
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
  echo "weather-notify: no feishu chat_id found" >&2
  exit 1
fi

python3 - "$CHAT_ID" <<'PY'
import json, sys, urllib.request

chat_id = sys.argv[1]
app_id = __import__("os").environ["FEISHU_APP_ID"]
app_secret = __import__("os").environ["FEISHU_APP_SECRET"]

DESC = {
    0: "晴", 1: "晴间多云", 2: "多云", 3: "阴", 45: "有雾", 48: "雾凇",
    51: "小毛毛雨", 53: "毛毛雨", 55: "大毛毛雨", 56: "冻毛毛雨", 57: "强冻毛毛雨",
    61: "小雨", 63: "中雨", 65: "大雨", 66: "冻雨", 67: "强冻雨",
    71: "小雪", 73: "中雪", 75: "大雪", 77: "米雪",
    80: "阵雨", 81: "强阵雨", 82: "暴雨", 85: "阵雪", 86: "强阵雪",
    95: "雷阵雨", 96: "雷阵雨伴冰雹", 99: "强雷暴伴冰雹",
}


def get(url, timeout=15):
    with urllib.request.urlopen(url, timeout=timeout) as r:
        return json.load(r)


def post(url, payload, headers=None):
    data = json.dumps(payload).encode()
    req = urllib.request.Request(url, data=data, method="POST")
    req.add_header("Content-Type", "application/json; charset=utf-8")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    with urllib.request.urlopen(req, timeout=15) as r:
        return json.load(r)


w = get(
    "https://api.open-meteo.com/v1/forecast?latitude=39.9042&longitude=116.4074"
    "&current=temperature_2m,apparent_temperature,relative_humidity_2m,weather_code,"
    "wind_speed_10m,wind_direction_10m"
    "&daily=temperature_2m_max,temperature_2m_min,precipitation_probability_max"
    "&timezone=Asia%2FShanghai&forecast_days=1"
)
cur, day = w["current"], w["daily"]
rc = cur["weather_code"]
rain = day["precipitation_probability_max"][0]
tmin, tmax = day["temperature_2m_min"][0], day["temperature_2m_max"][0]
wind = f'{cur["wind_speed_10m"]:.0f}km/h'
if rain >= 50:
    tip = "☂️ 降水概率高，带伞，路面湿滑注意脚下"
elif tmin <= 0:
    tip = "🧣 气温偏低，注意保暖防滑"
else:
    tip = "👌 天气尚可，出门前再看一眼实况"

hint = {
    "晴": "☀️", "晴间多云": "🌤", "多云": "⛅", "阴": "☁️", "有雾": "🌫",
    "小雨": "🌧", "中雨": "🌧", "大雨": "⛈", "小雪": "🌨", "中雪": "🌨", "大雪": "❄️",
    "雷阵雨": "⛈", "阵雨": "🌦", "小毛毛雨": "🌦", "毛毛雨": "🌦",
}.get(DESC.get(rc, ""), "🌡")

text = (
    f'{hint} 北京天气 · {w["current"]["time"][:10]} 更新\n'
    f'气温 {cur["temperature_2m"]:.0f}°C（体感 {cur["apparent_temperature"]:.0f}°C）· '
    f'{DESC.get(rc, f"天气码{rc}")}\n'
    f'湿度 {cur["relative_humidity_2m"]}% · 风 {wind}\n'
    f"今日 {tmin:.0f}~{tmax:.0f}°C · 降水概率 {rain}%\n"
    f"{tip}"
)

tok = post(
    "https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal",
    {"app_id": app_id, "app_secret": app_secret},
).get("tenant_access_token")
if not tok:
    raise SystemExit("weather-notify: tenant_access_token request failed")

res = post(
    "https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=chat_id",
    {"receive_id": chat_id, "msg_type": "text",
     "content": json.dumps({"text": text}, ensure_ascii=False)},
    {"Authorization": f"Bearer {tok}"},
)
if res.get("code") != 0:
    raise SystemExit(f'weather-notify: send failed code={res.get("code")} msg={res.get("msg")}')
print(text)
print(f"weather-notify: sent to {chat_id}")
PY
