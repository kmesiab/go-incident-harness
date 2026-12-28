set -euo pipefail
test "$PWD" = /project
test ! -S /var/run/docker.sock
test -z "${TEST_MODEL_KEY:-}"
test -n "$PGPASSWORD"
printf '%s\n' "$PGPASSWORD"
command -v tree
test "$(git -C app rev-parse HEAD)" = "$revision"
test -s app/internal/dashboard/static/index.html
sleep 6
python3 -m http.server 8787 --bind 127.0.0.1 --directory app/internal/dashboard/static >/tmp/server.log 2>&1 &
server=$!
trap 'kill "$server"' EXIT
playwright-mcp --help >/dev/null
playwright screenshot --browser chromium http://127.0.0.1:8787 /tmp/app.png
test -s /tmp/app.png
echo browser-ok
exit 0
