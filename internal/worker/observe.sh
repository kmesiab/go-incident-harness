#!/bin/sh
dir=$1
# Poll briefly on launch, then every 100 ms for about five seconds.
# Later observations return immediately.
i=0
if [ "$0" = incident-launch ]; then i=51; fi
alive() { read -r supervisor < "$dir/supervisor" && kill -0 "$supervisor" 2>/dev/null; }
while [ "$i" -gt 0 ] && [ ! -f "$dir/status" ] && [ ! -f "$dir/launch.failed" ]; do
    if [ -f "$dir/supervisor" ]; then alive || break; fi
    case $i in
        51) sleep 0.02 ;;
        50) sleep 0.08 ;;
        *) sleep 0.1 ;;
    esac
    i=$((i-1))
done
running=false
[ -f "$dir/pid" ] && alive && running=true
if [ -f "$dir/launch.failed" ]; then
    echo failed
    cat "$dir/launch.failed" >&2
    exit 125
elif [ ! -d "$dir" ]; then echo 'worker job directory missing' >&2; exit 125
elif [ -f "$dir/status.failed" ]; then cat "$dir/status.failed" >&2; exit 125
elif [ -f "$dir/status" ]; then
    read -r code < "$dir/status" || exit 125
    read -r duration < "$dir/duration" || duration=-1
    state=pending
    [ -f "$dir/stdout.done" ] && [ -f "$dir/stderr.done" ] && state=done
    if [ -f "$dir/stdout.failed" ] || [ -f "$dir/stderr.failed" ]; then state=capture-failed; fi
    # The first line is metadata. The remaining bytes belong to the command.
    echo "$state $code $duration"
    [ "$state" = done ] || exit 0
    if [ -f "$dir/stdout.truncated" ] || [ -f "$dir/stderr.truncated" ]; then exit 124; fi
    for stream in stdout stderr; do
        [ -f "$dir/$stream" ] && [ ! -L "$dir/$stream" ] || exit 125
    done
    cat "$dir/stdout" && cat "$dir/stderr" >&2 || exit 125
elif "$running"; then
    read -r pid group < "$dir/pid" || exit 125
    echo "running $pid $group"
else exit 125
fi
