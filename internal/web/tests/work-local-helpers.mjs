// Synthetic local server status for the control tests. No name, path or address of a real project.
export const STAMP = "2026-10-13T12:00:00Z";
export function localEntry(change = {}) {
  return {
    id: "en-1", record_key: "project:alpha", surface_id: "web", label: "Synthetic server", manager: "command", state: "stopped", readiness: "unchecked",
    reason: "", message: "", revision: 7, run_id: "", changed_at: "2026-10-13T11:59:00Z", can_start: true, can_stop: false, url: "",
    phases: [{ id: "command", label: "Server", state: "stopped", readiness: "unchecked", reason: "", message: "" }], notes: [], ...change
  };
}
export const localEnvelope = (enrollments = [localEntry()], change = {}) => ({ schema: "aid.controls/v1", availability: "ok", reason: "", epoch: "e-1", observed_at: STAMP, enrollments, ...change });
export const localUnavailable = (reason = "supervisor_absent") => ({ schema: "aid.controls/v1", availability: "unavailable", reason, epoch: "", observed_at: STAMP, enrollments: [] });
