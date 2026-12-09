#!/usr/bin/env bash
# Runs the interop tests against Mailpit, a real SMTP server, in Docker.
set -euo pipefail

image=axllent/mailpit:v1.34.1
host=smtp.test
dir=$(mktemp -d)
containers=()

cleanup() {
	if [ ${#containers[@]} -gt 0 ]; then
		docker rm -f "${containers[@]}" >/dev/null 2>&1 || true
	fi
	rm -rf "$dir"
}
trap cleanup EXIT

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=$host" \
	-addext "subjectAltName=DNS:$host" \
	-keyout "$dir/key.pem" -out "$dir/cert.pem" 2>/dev/null
echo "relayuser:relaypass" >"$dir/auth"
chmod 755 "$dir"
chmod 644 "$dir"/*

# start NAME MAILPIT_FLAG... runs a Mailpit container and waits until it is ready.
start() {
	local name=$1
	shift
	containers+=("$name")
	docker run -d --rm --name "$name" -v "$dir:/certs:ro" \
		-p 127.0.0.1::1025 -p 127.0.0.1::8025 "$image" \
		--smtp-tls-cert /certs/cert.pem --smtp-tls-key /certs/key.pem \
		--smtp-auth-file /certs/auth "$@" >/dev/null
	for _ in $(seq 1 50); do
		if docker exec "$name" /mailpit readyz >/dev/null 2>&1; then
			return
		fi
		sleep 0.2
	done
	echo "Mailpit container $name did not become ready" >&2
	docker logs "$name" >&2
	exit 1
}

host_port() {
	docker port "$1" "$2" | head -1 | sed 's/.*://'
}

tls=mailrelay-interop-tls-$$
starttls=mailrelay-interop-starttls-$$
start "$tls" --smtp-require-tls
start "$starttls" --smtp-require-starttls

MAILRELAY_INTEROP_HOST=$host \
	MAILRELAY_INTEROP_CA=$dir/cert.pem \
	MAILRELAY_INTEROP_TLS_SMTP_PORT=$(host_port "$tls" 1025/tcp) \
	MAILRELAY_INTEROP_TLS_API=http://127.0.0.1:$(host_port "$tls" 8025/tcp) \
	MAILRELAY_INTEROP_STARTTLS_SMTP_PORT=$(host_port "$starttls" 1025/tcp) \
	MAILRELAY_INTEROP_STARTTLS_API=http://127.0.0.1:$(host_port "$starttls" 8025/tcp) \
	go test -tags interop -run Interop -count=1 -v ./...
