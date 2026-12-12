#!/usr/bin/env bash
# Throwaway local CA plus a leaf for the QA mail stack, made in a container.
# SANs: maddy (compose network), localhost (CI loopback), qa-mail.local.
# Output: dist/qa-mail/tls/{ca.pem,fullchain.pem,privkey.pem}.
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
out="${QA_MAIL_TLS_OUT:-$repo/dist/qa-mail/tls}"
mkdir -p "$out"

docker run --rm --user "$(id -u):$(id -g)" -v "$out:/tls" -w /tls --entrypoint sh \
  alpine/openssl:3.5.4@sha256:42c7389ef077aed0eb4e96d0abbd094083d701bbaff1313073b061c0c9cd8278 -ec '
rm -f ca.pem ca.key leaf.csr leaf.cnf fullchain.pem privkey.pem
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes \
  -keyout ca.key -out ca.pem -days 30 -subj "/CN=qa-mail dev CA"
cat > leaf.cnf <<CNF
[req]
distinguished_name = dn
req_extensions = ext
prompt = no
[dn]
CN = maddy
[ext]
subjectAltName = DNS:maddy, DNS:localhost, DNS:qa-mail.local, IP:127.0.0.1
extendedKeyUsage = serverAuth
CNF
openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes \
  -keyout privkey.pem -out leaf.csr -config leaf.cnf
openssl x509 -req -in leaf.csr -CA ca.pem -CAkey ca.key -CAcreateserial \
  -days 30 -extfile leaf.cnf -extensions ext -out fullchain.pem
cat ca.pem >> fullchain.pem
rm -f ca.key leaf.csr leaf.cnf ca.srl
chmod 644 ca.pem fullchain.pem privkey.pem
'
echo "CA for clients: $out/ca.pem"
