#!/usr/bin/env bash
set -euo pipefail

OUT_DIR="${1:-certs}"
DAYS="${CERT_DAYS:-365}"
SERVICES=(auth wallet transfer gateway notification reconcile)

mkdir -p "${OUT_DIR}"

if [[ ! -f "${OUT_DIR}/ca.key" || ! -f "${OUT_DIR}/ca.crt" ]]; then
  echo "Generating local dev CA in ${OUT_DIR}/..."
  openssl req -x509 -newkey rsa:4096 -nodes -days "${DAYS}" \
    -keyout "${OUT_DIR}/ca.key" \
    -out "${OUT_DIR}/ca.crt" \
    -subj "/CN=payments-local-ca/O=Payments Dev"
fi

for svc in "${SERVICES[@]}"; do
  echo "Generating mTLS certificate for ${svc}..."
  extfile="$(mktemp)"
  cat > "${extfile}" <<EOF
basicConstraints=CA:FALSE
keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth,clientAuth
subjectAltName=DNS:localhost,DNS:${svc},DNS:${svc}.local,IP:127.0.0.1
EOF

  openssl req -newkey rsa:2048 -nodes \
    -keyout "${OUT_DIR}/${svc}.key" \
    -out "${OUT_DIR}/${svc}.csr" \
    -subj "/CN=${svc}/O=Payments Dev"

  openssl x509 -req -days "${DAYS}" \
    -in "${OUT_DIR}/${svc}.csr" \
    -CA "${OUT_DIR}/ca.crt" \
    -CAkey "${OUT_DIR}/ca.key" \
    -CAcreateserial \
    -out "${OUT_DIR}/${svc}.crt" \
    -extfile "${extfile}"

  rm -f "${OUT_DIR}/${svc}.csr" "${extfile}"
  chmod 600 "${OUT_DIR}/${svc}.key"
done

chmod 600 "${OUT_DIR}/ca.key"
echo "Done. Certificates written to ${OUT_DIR}/"
