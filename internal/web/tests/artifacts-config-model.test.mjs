import test from "node:test";
import assert from "node:assert/strict";

import {
  ARTIFACTS_CONFIG_SCHEMA,
  ArtifactsConfigDataError,
  artifactsConfigNotice,
  artifactsConfigSaveOutcome,
  cloneArtifactsConfig,
  defaultArtifactsConfig,
  missingWorkspaceRoots,
  sameArtifactsConfig,
  validateArtifactsConfigEnvelope
} from "../static/artifacts-config-model.js";

function sampleEnvelope(overrides = {}) {
  return {
    schema: ARTIFACTS_CONFIG_SCHEMA,
    available: true,
    writable: true,
    persistent: true,
    reason: null,
    configPath: "/Users/demo/.config/aid/artifacts.json",
    legacySource: false,
    customHarnessRoots: false,
    exists: true,
    revision: "abc123",
    builtInHarnesses: ["claude", "codex", "cursor", "gemini", "t3", "system-temp"],
    workspaceRoots: ["/Users/demo/code"],
    config: {
      roots: [{ path: "/Users/demo/Projects", mode: "discover", maxDepth: 7 }],
      exclude: ["dist"],
      harnesses: ["claude", "t3"],
      limits: { maxFiles: 100000, maxSeconds: 90 }
    },
    ...overrides
  };
}

test("validateArtifactsConfigEnvelope accepts valid envelope, fractional limits, and rejects drift/duplicates", () => {
  const valid = validateArtifactsConfigEnvelope(sampleEnvelope());
  assert.equal(valid.schema, ARTIFACTS_CONFIG_SCHEMA);
  assert.equal(valid.config.roots.length, 1);
  assert.deepEqual(valid.config.harnesses, ["claude", "t3"]);

  const fractional = validateArtifactsConfigEnvelope(sampleEnvelope({
    config: {
      roots: [{ path: "/tmp/x", mode: "discover", maxDepth: 4 }],
      exclude: [],
      harnesses: ["claude"],
      limits: { maxFiles: 5000000, maxSeconds: 0.25 }
    }
  }));
  assert.equal(fractional.config.limits.maxSeconds, 0.25);

  assert.throws(
    () => validateArtifactsConfigEnvelope(sampleEnvelope({ schema: "aid.artifacts-config/99" })),
    err => err instanceof ArtifactsConfigDataError && err.code === "schema"
  );
  assert.throws(
    () => validateArtifactsConfigEnvelope(sampleEnvelope({ extra: true })),
    err => err instanceof ArtifactsConfigDataError && err.code === "invalid"
  );
  assert.throws(
    () => validateArtifactsConfigEnvelope(sampleEnvelope({
      config: {
        roots: [{ path: "/tmp/x", mode: "bogus", maxDepth: 4 }],
        exclude: [],
        harnesses: [],
        limits: { maxFiles: 100, maxSeconds: 10 }
      }
    })),
    err => err instanceof ArtifactsConfigDataError && err.code === "invalid"
  );
  assert.throws(
    () => validateArtifactsConfigEnvelope(sampleEnvelope({
      config: {
        roots: [{ path: "/tmp/x", mode: "discover", maxDepth: 4 }],
        exclude: [],
        harnesses: ["claude", "claude"],
        limits: { maxFiles: 100, maxSeconds: 10 }
      }
    })),
    err => err instanceof ArtifactsConfigDataError && err.code === "invalid"
  );
});

test("sameArtifactsConfig, cloneArtifactsConfig, and missingWorkspaceRoots", () => {
  const base = defaultArtifactsConfig();
  base.roots.push({ path: "/Users/demo/Projects", mode: "discover", maxDepth: 7 });
  const copy = cloneArtifactsConfig(base);
  assert.equal(sameArtifactsConfig(base, copy), true);
  copy.exclude.push("*.bak");
  assert.equal(sameArtifactsConfig(base, copy), false);

  assert.deepEqual(
    missingWorkspaceRoots(base, ["/Users/demo/Projects", "/Users/demo/code"]),
    ["/Users/demo/code"]
  );
});

test("artifactsConfigSaveOutcome and artifactsConfigNotice cover legacy, custom harness, and conflict states", () => {
  assert.equal(artifactsConfigSaveOutcome(409, "artifacts-config-conflict"), "conflict");
  assert.equal(artifactsConfigSaveOutcome(409, "scan-running"), "scan-running");
  assert.equal(artifactsConfigSaveOutcome(422, "artifacts-config-invalid"), "invalid");
  assert.equal(artifactsConfigSaveOutcome(503, "artifacts-config-unavailable"), "unavailable");
  assert.equal(artifactsConfigSaveOutcome(503, "artifacts-config-write-uncertain"), "uncertain");
  assert.equal(artifactsConfigSaveOutcome(400, "bad-request"), "refused");

  assert.match(artifactsConfigNotice(sampleEnvelope({ legacySource: true }), null), /older file/);
  assert.match(artifactsConfigNotice(sampleEnvelope({ customHarnessRoots: true }), null), /harness_roots/i);
  assert.match(artifactsConfigNotice(sampleEnvelope({ exists: false }), null), /Save Artifacts settings/);
  assert.match(artifactsConfigNotice(null, "schema"), /reload/i);
});
