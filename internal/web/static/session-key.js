// The keys that let this browser prove an earlier sign-in after AID restarts.
// IndexedDB keeps them for this origin only, and both are non-extractable: page
// code can use them but can never read or send them.
//
// The signing key proves the browser. The server key, given once at sign-in,
// checks that a challenge comes from a holder of AID's token, so the browser
// does not sign for a stranger on the port. It cannot tell whether a genuine
// challenge was relayed.

const DATABASE = "aid-session", STORE = "keys", CURRENT = "current", PENDING = "pending";
const ALGORITHM = { name: "ECDSA", namedCurve: "P-256" };
const SIGNATURE = { name: "ECDSA", hash: "SHA-256" };
const SERVER_PROOF = { name: "HMAC", hash: "SHA-256" };
const RESUME_DOMAIN = "aid-session-resume-v1", CHALLENGE_DOMAIN = "aid-session-challenge-v1";
const CHALLENGE = /^[A-Za-z0-9_-]{32,128}$/;
// 32 bytes as unpadded base64url.
const DIGEST = /^[A-Za-z0-9_-]{43}$/;

const base64url = buffer => btoa(String.fromCharCode(...new Uint8Array(buffer)))
  .replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
const digestBytes = value => {
  if (typeof value !== "string" || !DIGEST.test(value)) throw new Error("session-key-malformed");
  return Uint8Array.from(atob(value.replaceAll("-", "+").replaceAll("_", "/")), character => character.charCodeAt(0));
};
const utf8 = value => new TextEncoder().encode(value);

// Reading indexedDB can itself throw where site storage is blocked, so it is
// looked up inside each operation.
export function browserSessionKeys({ database = () => globalThis.indexedDB, crypto = globalThis.crypto, authority = globalThis.location?.host } = {}) {
  const subtle = crypto?.subtle;
  const available = () => Boolean(subtle && authority && database());
  const open = () => new Promise((resolve, reject) => {
    const request = database().open(DATABASE, 1);
    request.onupgradeneeded = () => request.result.createObjectStore(STORE);
    request.onsuccess = () => resolve(request.result);
    request.onerror = request.onblocked = () => reject(new Error("session-key-storage"));
  });
  const run = async (mode, action) => {
    const opened = await open();
    try {
      return await new Promise((resolve, reject) => {
        const transaction = opened.transaction(STORE, mode);
        const request = action(transaction.objectStore(STORE));
        transaction.oncomplete = () => resolve(request.result);
        transaction.onerror = transaction.onabort = () => reject(new Error("session-key-storage"));
      });
    } finally { opened.close(); }
  };

  return {
    // A new signing key that this browser has proved it can store, or null when
    // it has no such storage. keep() makes it the current one, together with the
    // server key, once the server has enrolled it.
    async create() {
      if (!available()) return null;
      const { privateKey, publicKey } = await subtle.generateKey(ALGORITHM, false, ["sign"]);
      const exported = base64url(await subtle.exportKey("raw", publicKey));
      await run("readwrite", store => store.put({ privateKey }, PENDING));
      return {
        publicKey: exported,
        async keep(serverKey) {
          const checks = await subtle.importKey("raw", digestBytes(serverKey), SERVER_PROOF, false, ["verify"]);
          await run("readwrite", store => {
            store.delete(PENDING);
            return store.put({ privateKey, serverKey: checks }, CURRENT);
          });
        }
      };
    },
    // One attempt to resume, or null when this browser has no key. answer()
    // signs a challenge for this exact origin, and only when it is well formed
    // and the server proved itself over the nonce; otherwise it returns null.
    async load() {
      if (!available()) return null;
      const keys = await run("readonly", store => store.get(CURRENT));
      if (!keys?.privateKey || !keys.serverKey) return null;
      const nonce = base64url(crypto.getRandomValues(new Uint8Array(32)));
      return {
        nonce,
        async answer(challenge, proof) {
          if (typeof challenge !== "string" || !CHALLENGE.test(challenge) || typeof proof !== "string" || !DIGEST.test(proof)) return null;
          const genuine = await subtle.verify("HMAC", keys.serverKey, digestBytes(proof), utf8(`${CHALLENGE_DOMAIN}\n${nonce}\n${challenge}`));
          if (!genuine) return null;
          return base64url(await subtle.sign(SIGNATURE, keys.privateKey, utf8(`${RESUME_DOMAIN}\n${authority}\n${challenge}`)));
        }
      };
    },
    async forget() {
      if (!available()) return;
      await run("readwrite", store => {
        store.delete(PENDING);
        return store.delete(CURRENT);
      });
    }
  };
}
