import test from "node:test";
import assert from "node:assert/strict";
import { createHmac, webcrypto } from "node:crypto";
import { browserSessionKeys } from "../static/session-key.js";

const AUTHORITY = "127.0.0.1:43999";
const SERVER_KEY = Buffer.alloc(32, 7);
const CHALLENGE = "c".repeat(43);

// The part of IndexedDB the module uses, with one store per database.
function storage() {
  const rows = new Map();
  const fail = { open: false, write: false };
  const settle = (target, name) => setImmediate(() => target[name]?.());
  const database = {
    createObjectStore() {},
    close() {},
    transaction(_, mode) {
      const transaction = {};
      const refuse = mode === "readwrite" && fail.write;
      const act = run => { const request = {}; if (!refuse) request.result = run(); return request; };
      settle(transaction, refuse ? "onabort" : "oncomplete");
      transaction.objectStore = () => ({
        get: key => act(() => rows.get(key)),
        put: (value, key) => act(() => { rows.set(key, value); }),
        delete: key => act(() => { rows.delete(key); })
      });
      return transaction;
    }
  };
  return { rows, fail, open: () => { const request = { result: database }; settle(request, fail.open ? "onerror" : "onsuccess"); return request; } };
}
const keysOf = (store, options = {}) => browserSessionKeys({ database: () => store, crypto: webcrypto, authority: AUTHORITY, ...options });
const prove = (nonce, challenge, key = SERVER_KEY) => createHmac("sha256", key).update(`aid-session-challenge-v1\n${nonce}\n${challenge}`).digest("base64url");

async function enrolled(store = storage()) {
  const keys = keysOf(store);
  const created = await keys.create();
  await created.keep(SERVER_KEY.toString("base64url"));
  return { store, keys, created };
}

test("a key is stored before it is offered, becomes current only when kept, and cannot be exported", async () => {
  const store = storage();
  const keys = keysOf(store);
  const created = await keys.create();
  assert.equal(Buffer.from(created.publicKey, "base64url").length, 65);
  assert.deepEqual([...store.rows.keys()], ["pending"]);
  assert.equal(await keys.load(), null, "a pending key resumes nothing");
  await created.keep(SERVER_KEY.toString("base64url"));
  assert.deepEqual([...store.rows.keys()], ["current"]);
  const { privateKey, serverKey } = store.rows.get("current");
  assert.deepEqual([privateKey.extractable, [...privateKey.usages], serverKey.extractable, [...serverKey.usages]], [false, ["sign"], false, ["verify"]]);
  await assert.rejects(webcrypto.subtle.exportKey("pkcs8", privateKey));
  await assert.rejects(webcrypto.subtle.exportKey("raw", serverKey));
});

test("a proven challenge is signed for this origin, with a fresh nonce each time", async () => {
  const { keys, created } = await enrolled();
  const first = await keys.load(), second = await keys.load();
  assert.notEqual(first.nonce, second.nonce);
  assert.equal(Buffer.from(first.nonce, "base64url").length, 32);
  const signature = await first.answer(CHALLENGE, prove(first.nonce, CHALLENGE));
  const publicKey = await webcrypto.subtle.importKey("raw", Buffer.from(created.publicKey, "base64url"), { name: "ECDSA", namedCurve: "P-256" }, false, ["verify"]);
  const valid = message => webcrypto.subtle.verify({ name: "ECDSA", hash: "SHA-256" }, publicKey, Buffer.from(signature, "base64url"), Buffer.from(message));
  assert.equal(await valid(`aid-session-resume-v1\n${AUTHORITY}\n${CHALLENGE}`), true);
  assert.equal(await valid(`aid-session-resume-v1\n127.0.0.1:9000\n${CHALLENGE}`), false);
});

test("nothing is signed for a malformed challenge or an unproven server", async () => {
  const { keys } = await enrolled();
  const attempt = await keys.load();
  for (const challenge of [undefined, null, 7, "", "c".repeat(31), "c".repeat(129), `${CHALLENGE}\n`, `${CHALLENGE}=`, `${CHALLENGE}\n127.0.0.1:9000`]) {
    assert.equal(await attempt.answer(challenge, prove(attempt.nonce, challenge)), null, String(challenge));
  }
  const other = await keys.load();
  for (const proof of [undefined, "", "x", "A".repeat(43), prove(attempt.nonce, CHALLENGE, Buffer.alloc(32, 8)), prove(other.nonce, CHALLENGE), prove(attempt.nonce, "d".repeat(43))]) {
    assert.equal(await attempt.answer(CHALLENGE, proof), null, String(proof));
  }
});

test("missing, blocked and full storage are told apart from no key", async () => {
  for (const options of [{ database: () => undefined }, { crypto: {} }, { authority: "" }]) {
    const keys = keysOf(storage(), options);
    assert.deepEqual([await keys.create(), await keys.load(), await keys.forget()], [null, null, undefined]);
  }
  const blocked = keysOf(storage(), { database: () => { throw new Error("SecurityError"); } });
  await assert.rejects(blocked.create());
  await assert.rejects(blocked.load());
  await assert.rejects(blocked.forget());

  const { store, keys } = await enrolled();
  const before = store.rows.get("current");
  store.fail.write = true;
  await assert.rejects(keys.create());
  store.fail.write = false;
  const created = await keys.create();
  for (const malformed of [undefined, "", "short", `${"A".repeat(42)}=`]) await assert.rejects(created.keep(malformed));
  store.fail.write = true;
  await assert.rejects(created.keep(SERVER_KEY.toString("base64url")));
  assert.equal(store.rows.get("current"), before, "a failed sign-in keeps the earlier key");
  store.fail.open = true;
  await assert.rejects(keys.load());
  store.fail.open = store.fail.write = false;
  await keys.create();
  assert.deepEqual([...store.rows.keys()].sort(), ["current", "pending"]);
  await keys.forget();
  assert.deepEqual([...store.rows.keys()], [], "no key is left behind, kept or pending");
  assert.equal(await keys.load(), null);
});
