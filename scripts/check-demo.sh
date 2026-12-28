#!/usr/bin/env bash
# Checks from outside that the demo server is up: its web pages, its
# certificate, and that mlmsub receives live video and audio from it.
#
# usage: scripts/check-demo.sh [host]
#
# MLMSUB names the mlmsub binary (default out/mlmsub, see `make mlmsub`).
# ATTEMPTS and PAUSE (seconds) say how often a failing check is tried, so that
# a restart of the server does not count as an outage.
set -uo pipefail

host=${1:-moqlivemock.demo.osaas.io}
mlmsub=${MLMSUB:-out/mlmsub}
attempts=${ATTEMPTS:-3}
pause=${PAUSE:-90}

# A stream that runs for the whole of duration gives about twice these sizes.
duration=8
min_video_bytes=150000
min_audio_bytes=50000
cert_days=14

if [ ! -x "$mlmsub" ]; then
	echo "no mlmsub binary at $mlmsub, build it with: make mlmsub" >&2
	exit 2
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

check_page() {
	local code
	code=$(curl -s -o /dev/null -m 15 -w '%{http_code}' "https://$host$1")
	if [ "$code" != 200 ]; then
		echo "FAIL page $1: HTTP status $code"
		return 1
	fi
	echo "ok   page $1"
}

check_cert() {
	if ! echo | openssl s_client -connect "$host:443" -servername "$host" 2>/dev/null |
		openssl x509 -noout -checkend $((cert_days * 86400)) >/dev/null 2>&1; then
		echo "FAIL certificate: missing, or expires within $cert_days days"
		return 1
	fi
	echo "ok   certificate valid for $cert_days days or more"
}

# check_media url draft
check_media() {
	local video=$tmp/video audio=$tmp/audio log=$tmp/log vsize asize
	rm -f "$video" "$audio"
	# mlmsub ends with an error when its duration is up, so what it received
	# is what counts.
	"$mlmsub" -addr "$1" -draft "$2" -duration $duration -qlog /dev/null \
		-videoout "$video" -audioout "$audio" >"$log" 2>&1
	vsize=$(($(cat "$video" 2>/dev/null | wc -c)))
	asize=$(($(cat "$audio" 2>/dev/null | wc -c)))
	if [ $vsize -lt $min_video_bytes ] || [ $asize -lt $min_audio_bytes ]; then
		echo "FAIL media $1 draft-$2: $vsize bytes video, $asize bytes audio in $duration s"
		grep -E 'level=(WARN|ERROR)|^panic' "$log" | head -5
		return 1
	fi
	echo "ok   media $1 draft-$2: $vsize bytes video, $asize bytes audio"
}

check_all() {
	local failed=0
	check_page / || failed=1
	check_page /warp-player/ || failed=1
	check_page /fingerprint || failed=1
	check_cert || failed=1
	check_media "https://$host/moq" 22 || failed=1
	check_media "https://$host/moq" 18 || failed=1
	check_media "moqt://$host:443" 22 || failed=1
	return $failed
}

for ((i = 1; i <= attempts; i++)); do
	echo "attempt $i of $attempts: $host"
	if check_all; then
		exit 0
	fi
	if [ "$i" -lt "$attempts" ]; then
		sleep "$pause"
	fi
done
echo "the demo at $host failed $attempts checks in a row"
exit 1
