#!/bin/sh
# Sample --notify-cmd for askpw: sends an email with the Cloudflare Email Service REST API.
#   Requires: curl, jq
#   Environment:
#     CF_MAIL_ACCOUNT_ID  Cloudflare account ID
#     CF_MAIL_TOKEN       API token with the "Email Sending: Edit" permission only
#                         (askpw does not pass CLOUDFLARE_API_TOKEN to notifiers, and this one needs no more)
#     CF_MAIL_FROM        sender, on a domain onboarded to Email Sending (e.g. askpw@example.com)
#     CF_MAIL_TO          recipient; on the Workers Free plan, a verified destination address of the account
#     CF_MAIL_API_URL     API base URL, for tests only: leave it unset (only https or a local address is taken)
# The input URL, the addresses and the token are never passed as arguments, so ps cannot see them
# (jq reads the environment, the body goes through stdin, the header through fd 3).
# Mail services that scan links may open the URL first; with Cloudflare Access they stop at the login.
set -eu
: "${CF_MAIL_ACCOUNT_ID:?}" "${CF_MAIL_TOKEN:?}" "${CF_MAIL_FROM:?}" "${CF_MAIL_TO:?}"
api="${CF_MAIL_API_URL:-https://api.cloudflare.com/client/v4}"
case "$api" in
  *@*|*[[:space:][:cntrl:]]*) echo "cloudflare-email.sh: CF_MAIL_API_URL is not a plain URL" >&2; exit 1 ;;
  https://*|http://127.0.0.1:*) ;;
  *) echo "cloudflare-email.sh: CF_MAIL_API_URL must be an https URL" >&2; exit 1 ;;
esac
case "$CF_MAIL_ACCOUNT_ID" in
  *[!0-9a-f]*|"") echo "cloudflare-email.sh: CF_MAIL_ACCOUNT_ID is not an account ID" >&2; exit 1 ;;
esac
case "$CF_MAIL_TOKEN" in
  *[!A-Za-z0-9_.-]*) echo "cloudflare-email.sh: CF_MAIL_TOKEN has characters a token does not have" >&2; exit 1 ;;
esac

# A separate step, so a jq error stops here instead of sending an empty mail.
body=$(jq '
  env.CF_MAIL_FROM as $from | env.CF_MAIL_TO as $to |
  ((.expires_at // "")[19:] | if . == "Z" then "UTC" else . end) as $tz |
  if .event == "prompt" then
    {from: $from, to: $to,
     subject: "Input requested: \(.label)",
     text: "\(.host): \(.prompt)\(if .count > 1 then " (attempt \(.count))" else "" end)\nExpires at \(.expires_at[11:16]) \($tz)\n\nOpen the page to answer:\n\(.url)\n"}
  else
    {from: $from, to: $to,
     subject: "Finished: \(.label)",
     text: "\(.host): exit code \(.code)\(if .reason != "exit" then " (\(.reason))" else "" end)\n"}
  end')

# No -f: the error body says why (such as an unverified recipient). It never holds the token.
res=$(printf '%s' "$body" |
  curl -sS --proto =http,https --globoff --connect-timeout 5 --max-time 10 -K /dev/fd/3 -H "Content-Type: application/json" --data-binary @- \
    -- "$api/accounts/$CF_MAIL_ACCOUNT_ID/email/sending/send" 3<<CONF
header = "Authorization: Bearer $CF_MAIL_TOKEN"
CONF
)
if ! printf '%s' "$res" | jq -e '.success == true' >/dev/null 2>&1; then
  printf '%s' "$res" | jq -r '"cloudflare-email.sh: " + ([.errors[]? | "\(.code) \(.message)"] | join("; "))' >&2 2>/dev/null ||
    echo "cloudflare-email.sh: unexpected response" >&2
  exit 1
fi
