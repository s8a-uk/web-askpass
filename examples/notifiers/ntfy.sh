#!/bin/sh
# Sample --notify-cmd for askpw: sends a notification to ntfy.
#   Requires: curl, jq
#   Environment: NTFY_URL (server URL, e.g. https://ntfy.example.com), NTFY_TOPIC, NTFY_TOKEN (optional)
# The input URL, the topic, the server URL and the token are never passed as arguments, so ps cannot
# see them (jq reads the environment, the body goes through stdin, the rest through fd 3).
# On a public server without access control, the topic name is the only secret: pick a long random one.
set -eu
: "${NTFY_URL:?}" "${NTFY_TOPIC:?}"
case "$NTFY_URL" in
  *[\"\\[:space:][:cntrl:]]*) echo "ntfy.sh: NTFY_URL has a quote, a backslash, a space or a control character" >&2; exit 1 ;;
  https://*|http://*) ;;
  *) echo "ntfy.sh: NTFY_URL is not an http or https URL" >&2; exit 1 ;;
esac
auth=""
if [ -n "${NTFY_TOKEN:-}" ]; then
  case "$NTFY_TOKEN" in
    *[!A-Za-z0-9_.-]*) echo "ntfy.sh: NTFY_TOKEN has characters a token does not have" >&2; exit 1 ;;
  esac
  auth="header = \"Authorization: Bearer $NTFY_TOKEN\""
fi

# A separate step, so a jq error stops here instead of posting an empty body.
body=$(jq '
  env.NTFY_TOPIC as $topic |
  if .event == "prompt" then
    {topic: $topic, priority: 4,
     title: "Input requested: \(.label)",
     message: "\(.host): \(.prompt)\(if .count > 1 then " (attempt \(.count))" else "" end)\nExpires at \(.expires_at[11:16]) \(.expires_at[19:] | if . == "Z" then "UTC" else . end)",
     click: .url,
     actions: [{action: "view", label: "Enter", url: .url, clear: true}]}
  else
    {topic: $topic,
     title: "Finished: \(.label)",
     message: "\(.host): exit code \(.code)\(if .reason != "exit" then " (\(.reason))" else "" end)"}
  end')

printf '%s' "$body" |
  curl -fsS --proto =http,https --globoff --connect-timeout 5 --max-time 10 -K /dev/fd/3 -H "Content-Type: application/json" --data-binary @- >/dev/null 3<<CONF
url = "$NTFY_URL"
$auth
CONF
