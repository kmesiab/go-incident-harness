#!/bin/sh
# Keep the command in the foreground so it inherits normal signal handling.
# Only the readers run asynchronously. They drain output past the limit.
set +m
mask=$(umask)
umask 077
dir=$1
shell=$2
cap=$4
limit=$5
fail() {
    printf '%s\n' "$1" > "$dir/launch.failed"
    exit 125
}
mkdir -m 700 -- "$dir" || exit 125
echo "$$" > "$dir/supervisor.tmp" && mv "$dir/supervisor.tmp" "$dir/supervisor" || fail 'unable to publish worker supervisor'
mkfifo "$dir/stdout.pipe" "$dir/stderr.pipe" || fail 'unable to create worker output pipes'
capture() {
    if command -v head >/dev/null; then
        head -c "$limit"
    else
        dd bs=1 count="$limit" 2>/dev/null
    fi > "$file.partial" || return 1
    cat >/dev/null || return 1
    size=$(wc -c < "$file.partial") || return 1
    if [ "$size" -eq "$limit" ]; then
        rm "$file.partial" && echo "output truncated at $cap bytes" > "$file.truncated" || return 1
    else
        mv "$file.partial" "$file" || return 1
    fi
    : > "$file.done"
}
for stream in stdout stderr; do
    file=$dir/$stream
    (capture || { cat >/dev/null; : > "$file.failed"; }) < "$file.pipe" &
done
group=0
if command -v setsid >/dev/null; then group=1; fi
runner='dir=$1
exec </dev/null >"$dir/stdout.pipe" 2>"$dir/stderr.pipe"
if ! (echo "$$ $4" > "$dir/pid.tmp" && mv "$dir/pid.tmp" "$dir/pid"); then
    echo "unable to publish worker process identity" > "$dir/launch.failed"
    exit 125
fi
read -r start rest < /proc/uptime && echo "$start" > "$dir/started"
umask "$5"
exec "$2" -c "$3"'
set -- "$shell" -c "$runner" incident-runner "$dir" "$shell" "$3" "$group" "$mask"
if [ "$group" = 1 ]; then set -- setsid "$@"; fi
"$@"
code=$?
duration=-1
if read -r end rest < /proc/uptime && read -r start < "$dir/started"; then
    case "$end:$start" in
        *[!0-9.:]*) ;;
        *.[0-9][0-9]:*.[0-9][0-9])
            duration=$(( (${end%.*}-${start%.*})*100 + 1${end#*.} - 1${start#*.} ));;
    esac
fi
echo "$duration" > "$dir/duration"
# Allow capture to finish, without waiting indefinitely for inherited pipes.
for delay in 0.005 0.095 0.1 0.1 0.1 0.1; do
    [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] && break
    sleep "$delay"
done
echo "$code" > "$dir/status.tmp" && mv "$dir/status.tmp" "$dir/status" || {
    echo 'unable to publish worker exit status' > "$dir/status.failed"
    exit 125
}
