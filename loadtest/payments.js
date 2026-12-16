import { check, sleep } from "k6";
import { Counter, Rate } from "k6/metrics";
import {
  createWallet,
  deposit,
  getBalance,
  registerAndLogin,
  transfer,
  uuidv4,
} from "./lib/client.js";

const BASE_URL = __ENV.BASE_URL || "http://localhost:8080";
const VUS = Number(__ENV.VUS || 20);
const DURATION = __ENV.DURATION || "30s";
const WALLET_COUNT = Number(__ENV.WALLET_COUNT || 6);
const INITIAL_DEPOSIT_MINOR = Number(__ENV.INITIAL_DEPOSIT_MINOR || 1000000); // $10,000.00 per wallet

const serverErrors = new Counter("payment_server_errors");
const conservationViolations = new Counter("payment_conservation_violations");
const idempotentReplays = new Counter("payment_idempotent_replays");
const non5xxRate = new Rate("payment_non_5xx_rate");

export const options = {
  scenarios: {
    mixed_contention: {
      executor: "constant-vus",
      vus: VUS,
      duration: DURATION,
    },
  },
  thresholds: {
    http_req_duration: ["p(95)<500", "p(99)<1200"],
    payment_non_5xx_rate: ["rate==1.0"],
    payment_server_errors: ["count==0"],
    payment_conservation_violations: ["count==0"],
  },
};

export function setup() {
  const runId = uuidv4().slice(0, 8);
  const accounts = [];
  let totalDeposited = 0;

  for (let i = 0; i < WALLET_COUNT; i++) {
    const email = `k6-${runId}-${i}@example.com`;
    const password = "k6-strong-password-1234";
    const token = registerAndLogin(BASE_URL, email, password);
    const walletId = createWallet(BASE_URL, token, "USD");

    const depRes = deposit(BASE_URL, token, walletId, INITIAL_DEPOSIT_MINOR, "USD");
    if (depRes.status !== 201) {
      throw new Error(`seed deposit failed for wallet ${walletId}: ${depRes.status} ${depRes.body}`);
    }

    totalDeposited += INITIAL_DEPOSIT_MINOR;
    accounts.push({ email, token, walletId });
  }

  return { accounts, totalDeposited };
}

function recordResponse(res, allowedStatuses) {
  const is5xx = res.status >= 500 || res.status === 0;
  non5xxRate.add(!is5xx);
  if (is5xx) {
    serverErrors.add(1);
  }
  return check(res, {
    "no 5xx server error": () => !is5xx,
    "expected status": (r) => allowedStatuses.includes(r.status),
  });
}

export default function (data) {
  const accounts = data.accounts;
  // Bias the first two wallets ("hot wallets") ~50% of the time to create lock contention.
  const useHotPair = Math.random() < 0.5 && accounts.length >= 2;
  const fromIdx = useHotPair
    ? Math.floor(Math.random() * 2)
    : Math.floor(Math.random() * accounts.length);
  let toIdx = useHotPair
    ? 1 - fromIdx
    : Math.floor(Math.random() * accounts.length);
  if (toIdx === fromIdx) {
    toIdx = (fromIdx + 1) % accounts.length;
  }

  const sender = accounts[fromIdx];
  const receiver = accounts[toIdx];
  const roll = Math.random();

  if (roll < 0.25) {
    // Balance read
    const res = getBalance(BASE_URL, sender.token, sender.walletId);
    recordResponse(res, [200]);
  } else if (roll < 0.40) {
    // Duplicate idempotency-key retry test: send the same key twice sequentially
    const idemKey = `k6-retry-${__VU}-${__ITER}`;
    const amount = 100 + Math.floor(Math.random() * 500);

    const first = transfer(BASE_URL, sender.token, sender.walletId, receiver.walletId, amount, "USD", idemKey);
    recordResponse(first, [201, 409, 422]);

    if (first.status === 201) {
      const replay = transfer(BASE_URL, sender.token, sender.walletId, receiver.walletId, amount, "USD", idemKey);
      recordResponse(replay, [201, 409]);
      if (replay.status === 201 && replay.headers["Idempotent-Replayed"] === "true") {
        idempotentReplays.add(1);
      }
      check(replay, {
        "idempotent replay returns 201": (r) => r.status === 201,
      });
    }
  } else {
    // Standard concurrent transfer (may return 422 insufficient_funds under hot-wallet drain)
    const amount = 100 + Math.floor(Math.random() * 2500);
    const res = transfer(BASE_URL, sender.token, sender.walletId, receiver.walletId, amount, "USD");
    recordResponse(res, [201, 409, 422]);
  }

  sleep(0.05);
}

export function teardown(data) {
  let actualSum = 0;
  for (const acct of data.accounts) {
    const res = getBalance(BASE_URL, acct.token, acct.walletId);
    if (res.status !== 200) {
      conservationViolations.add(1);
      throw new Error(`teardown balance check failed for ${acct.walletId}: ${res.status}`);
    }
    const bal = res.json("balance");
    if (bal < 0) {
      conservationViolations.add(1);
      throw new Error(`negative balance detected on ${acct.walletId}: ${bal}`);
    }
    actualSum += bal;
  }

  if (actualSum !== data.totalDeposited) {
    conservationViolations.add(1);
    throw new Error(
      `conservation of money violated: sum(balances)=${actualSum}, totalDeposited=${data.totalDeposited}`
    );
  }
}
