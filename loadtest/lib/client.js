import http from "k6/http";

export function uuidv4() {
  return "xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx".replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    const v = c === "x" ? r : (r & 0x3) | 0x8;
    return v.toString(16);
  });
}

export function authHeaders(token, idemKey) {
  const headers = {
    "Content-Type": "application/json",
  };
  if (token) {
    headers["Authorization"] = `Bearer ${token}`;
  }
  if (idemKey) {
    headers["Idempotency-Key"] = idemKey;
  }
  return headers;
}

export function registerAndLogin(baseUrl, email, password) {
  const regRes = http.post(
    `${baseUrl}/v1/auth/register`,
    JSON.stringify({ email, password }),
    { headers: authHeaders() }
  );
  if (regRes.status !== 201 && regRes.status !== 409) {
    throw new Error(`register ${email} failed: ${regRes.status} ${regRes.body}`);
  }

  const loginRes = http.post(
    `${baseUrl}/v1/auth/login`,
    JSON.stringify({ email, password }),
    { headers: authHeaders() }
  );
  if (loginRes.status !== 200) {
    throw new Error(`login ${email} failed: ${loginRes.status} ${loginRes.body}`);
  }

  return loginRes.json("access_token");
}

export function createWallet(baseUrl, token, currency = "USD") {
  const res = http.post(
    `${baseUrl}/v1/wallets`,
    JSON.stringify({ currency }),
    { headers: authHeaders(token) }
  );
  if (res.status !== 201) {
    throw new Error(`createWallet failed: ${res.status} ${res.body}`);
  }
  return res.json("id");
}

export function deposit(baseUrl, token, walletId, amount, currency = "USD", idemKey = uuidv4()) {
  return http.post(
    `${baseUrl}/v1/wallets/${walletId}/deposits`,
    JSON.stringify({ amount, currency }),
    { headers: authHeaders(token, idemKey) }
  );
}

export function transfer(baseUrl, token, fromWalletId, toWalletId, amount, currency = "USD", idemKey = uuidv4()) {
  return http.post(
    `${baseUrl}/v1/transfers`,
    JSON.stringify({
      from_wallet_id: fromWalletId,
      to_wallet_id: toWalletId,
      amount,
      currency,
    }),
    { headers: authHeaders(token, idemKey) }
  );
}

export function getBalance(baseUrl, token, walletId) {
  return http.get(`${baseUrl}/v1/wallets/${walletId}/balance`, {
    headers: authHeaders(token),
  });
}
