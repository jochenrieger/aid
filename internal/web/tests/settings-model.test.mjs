import test from "node:test";
import assert from "node:assert/strict";
import {
  SERVICES_SETTINGS_SCHEMA,
  ServicesSettingsDataError,
  defaultServicesSettings,
  sameServicesSettings,
  servicesSettingsNotice,
  servicesSettingsSaveOutcome,
  validateServicesSettings,
  validateServicesSettingsEnvelope
} from "../static/settings-model.js";
import { isSourceDisabledInSettings, sourceMessage, sourceTone } from "../static/model.js";

test("validateServicesSettingsEnvelope accepts all three valid envelope states", () => {
  const empty = validateServicesSettingsEnvelope({
    schema: SERVICES_SETTINGS_SCHEMA,
    available: true,
    persistent: true,
    reason: null,
    revision: 0,
    settings: null
  });
  assert.equal(empty.revision, 0);
  assert.equal(empty.settings, null);

  const saved = validateServicesSettingsEnvelope({
    schema: SERVICES_SETTINGS_SCHEMA,
    available: true,
    persistent: false,
    reason: null,
    revision: 2,
    settings: {
      sources: { containers: true, ddev: false, tailscale: false, launchd: true },
      containerRuntime: "colima"
    }
  });
  assert.equal(saved.revision, 2);
  assert.equal(saved.settings.sources.ddev, false);
  assert.equal(saved.settings.containerRuntime, "colima");

  const unavailable = validateServicesSettingsEnvelope({
    schema: SERVICES_SETTINGS_SCHEMA,
    available: false,
    persistent: true,
    reason: "foreign-host",
    revision: 0,
    settings: null
  });
  assert.equal(unavailable.available, false);
  assert.equal(unavailable.reason, "foreign-host");
});

test("validateServicesSettingsEnvelope rejects unknown schema and invalid shapes", () => {
  assert.throws(
    () => validateServicesSettingsEnvelope({ schema: "aid.services-settings/99", available: true, persistent: true, reason: null, revision: 0, settings: null }),
    err => err instanceof ServicesSettingsDataError && err.code === "schema"
  );
  assert.throws(
    () => validateServicesSettings({ sources: { containers: true, ddev: true, tailscale: true, launchd: true }, containerRuntime: "bogus" }),
    err => err instanceof ServicesSettingsDataError && err.code === "invalid"
  );
  assert.throws(
    () => validateServicesSettings({ sources: { containers: "yes", ddev: true, tailscale: true, launchd: true }, containerRuntime: "auto" }),
    err => err instanceof ServicesSettingsDataError && err.code === "invalid"
  );
});

test("sameServicesSettings, save outcome mapping, and notices work cleanly", () => {
  const a = defaultServicesSettings();
  const b = defaultServicesSettings();
  assert.equal(sameServicesSettings(a, b), true);
  b.sources.ddev = false;
  assert.equal(sameServicesSettings(a, b), false);
  assert.equal(servicesSettingsSaveOutcome(409, "revision-conflict"), "conflict");
  assert.equal(servicesSettingsSaveOutcome(503, "services-settings-write-uncertain"), "uncertain");
  assert.equal(servicesSettingsSaveOutcome(422, "services-settings-invalid"), "refused");
  assert.match(servicesSettingsNotice({ available: false, reason: "malformed" }, null), /unexpected format/);
});

test("disabled-in-settings source renders quietly with neutral tone", () => {
  const src = {
    id: "ddev",
    availability: "out-of-scope",
    freshness: "unknown",
    complete: false,
    coverage: "local",
    diagnostics: [{ code: "source-disabled-in-settings", message: "Disabled in Services settings." }]
  };
  assert.equal(isSourceDisabledInSettings(src), true);
  assert.equal(sourceMessage(src, "live", "projects"), "DDEV: Disabled in Settings");
  assert.equal(sourceTone(src, { now: Date.now(), uncertain: false, receivedAt: Date.now() }), "off");
});

test("multiple readServicesSettings during an in-flight save only issue one GET after save settles", async () => {
  const { DashboardClient } = await import("../static/client.js");
  let resolveSave;
  const saveStarted = new Promise(resolve => { resolveSave = resolve; });
  let releaseSave;
  const saveGate = new Promise(resolve => { releaseSave = resolve; });
  const getCalls = [];

  const env0 = { schema: SERVICES_SETTINGS_SCHEMA, available: true, persistent: true, reason: null, revision: 0, settings: null };
  const env1 = { schema: SERVICES_SETTINGS_SCHEMA, available: true, persistent: true, reason: null, revision: 1, settings: { sources: { containers: true, ddev: false, tailscale: true, launchd: true }, containerRuntime: "auto" } };

  const client = new DashboardClient({
    fetch: async (url, opts = {}) => {
      if (url === "/api/v1/services/settings" && (opts.method ?? "GET") === "GET") {
        getCalls.push({ url, signal: opts.signal });
        return { ok: true, status: 200, text: async () => JSON.stringify(getCalls.length === 1 ? env0 : env1) };
      }
      if (url === "/api/v1/services/settings/save") {
        resolveSave();
        await saveGate;
        return { ok: true, status: 200, text: async () => JSON.stringify(env1), json: async () => env1 };
      }
      return { ok: true, status: 200, json: async () => ({}) };
    },
    wall: () => 1000,
    monotonic: () => 100,
    visible: () => true,
    setTimer: () => 1,
    clearTimer: () => {},
    change: () => {},
    clear: () => {},
    loginComplete: () => {}
  });
  client.active = true;

  // Initial read unlocks editing.
  const first = await client.readServicesSettings();
  assert.equal(first.revision, 0);
  assert.equal(getCalls.length, 1);

  // Start a save, then trigger 3 overlapping reads while save is in flight.
  const savePromise = client.saveServicesSettings({ ifRevision: 0, settings: env1.settings });
  await saveStarted;
  const r1 = client.readServicesSettings();
  const r2 = client.readServicesSettings();
  const r3 = client.readServicesSettings();
  releaseSave();

  const [saveRes, res1, res2, res3] = await Promise.all([savePromise, r1, r2, r3]);
  assert.equal(saveRes.outcome, "saved");
  assert.equal(res1, null);
  assert.equal(res2, null);
  assert.equal(res3.revision, 1);
  // Only 1 initial GET + 1 GET from r3 after save settled; r1 and r2 issued zero GETs.
  assert.equal(getCalls.length, 2);
});
