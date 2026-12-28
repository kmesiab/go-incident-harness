#!/bin/bash
# Regression coverage for ghidra-analyze success and false-success cases.
# Uses the built Ghidra image and a real analyzeHeadless run.
set -euo pipefail

IMAGE="${GHIDRA_IMAGE:-incident-worker:ghidra}"
DOCKER="${DOCKER:-docker}"

"$DOCKER" run --rm -i --network none --user root \
	--entrypoint /bin/bash "$IMAGE" -s <<'EOF'
set -euo pipefail
binary=/usr/bin/file
fail_dir=/tmp/ghidra-fail
ok_dir=/tmp/ghidra-ok
missing_dir=/tmp/ghidra-missing

cat > /opt/ghidra-skill/ghidra_scripts/FailExport.java <<'JAVA'
import ghidra.app.script.GhidraScript;
public class FailExport extends GhidraScript {
	@Override
	public void run() throws Exception {
		this is not valid java
	}
}
JAVA

echo "=== failed script must not succeed ==="
set +e
ghidra-analyze -s FailExport.java -o "$fail_dir" "$binary" > /tmp/fail.stdout 2> /tmp/fail.stderr
fail_status=$?
set -e
echo "FAIL_EXPORT_EXIT:$fail_status"
echo "---- fail stdout ----"
cat /tmp/fail.stdout
echo "---- fail stderr ----"
cat /tmp/fail.stderr
echo "---- fail output dir ----"
ls -la "$fail_dir" || true
if [[ "$fail_status" -eq 0 ]]; then
	echo "wrapper reported success for FailExport.java" >&2
	exit 1
fi
if grep -q "Analysis complete" /tmp/fail.stdout /tmp/fail.stderr; then
	echo "wrapper printed Analysis complete after FailExport.java" >&2
	exit 1
fi

echo "=== missing script must fail ==="
set +e
ghidra-analyze -s DoesNotExist.java -o "$missing_dir" "$binary" > /tmp/missing.stdout 2> /tmp/missing.stderr
missing_status=$?
set -e
echo "MISSING_SCRIPT_EXIT:$missing_status"
if [[ "$missing_status" -eq 0 ]]; then
	echo "wrapper reported success for a missing script" >&2
	exit 1
fi

echo "=== ExportAll must succeed and write outputs ==="
ghidra-analyze -s ExportAll.java -o "$ok_dir" "$binary" > /tmp/ok.stdout 2> /tmp/ok.stderr
ok_status=$?
echo "EXPORT_ALL_EXIT:$ok_status"
echo "---- success stdout tail ----"
tail -20 /tmp/ok.stdout
echo "---- success output dir ----"
ls -la "$ok_dir"
for name in file_summary.txt file_decompiled.c file_functions.json file_strings.json file_symbols.json file_calls.json; do
	test -s "$ok_dir/$name"
done
grep -q "Analysis complete" /tmp/ok.stdout
echo WRAPPER_REGRESSION_OK
EOF
