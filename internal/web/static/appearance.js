export const APPEARANCE_KEY = "aid.appearance.v1";
const choices = new Set(["system", "light", "dark"]);
const order = ["system", "dark", "light"];
const labels = { system: "System", light: "Light", dark: "Dark" };

// Appearance is public preference data. It is independent of authentication,
// observation state, polling and the lifecycle of a dashboard session.
export function mountAppearance({ root, control, notice, lightMeta, darkMeta, storage }) {
  const report = message => {
    notice.textContent = message;
    notice.hidden = !message;
  };
  const apply = choice => {
    control.value = choice;
    control.setAttribute("data-choice", choice);
    const next = order[(order.indexOf(choice) + 1) % order.length];
    control.setAttribute("aria-label", `Appearance: ${labels[choice]}. Switch to ${labels[next].toLowerCase()}`);
    control.setAttribute("title", `Appearance: ${labels[choice]}`);
    if (choice === "system") root.removeAttribute("data-theme");
    else root.setAttribute("data-theme", choice);
    for (const [meta, theme] of [[lightMeta, "light"], [darkMeta, "dark"]]) {
      if (choice === theme) meta.removeAttribute("media");
      else meta.setAttribute("media", choice === "system" ? `(prefers-color-scheme: ${theme})` : "not all");
    }
  };
  let initial = "system";
  try {
    const saved = storage().getItem(APPEARANCE_KEY);
    if (saved === "light" || saved === "dark") initial = saved;
  } catch {
    report("Appearance could not be restored. Changes can still apply to this page.");
  }
  apply(initial);
  const change = () => {
    const choice = choices.has(control.value) ? control.value : "system";
    apply(choice);
    try {
      if (choice === "system") storage().removeItem(APPEARANCE_KEY);
      else storage().setItem(APPEARANCE_KEY, choice);
      report("");
    } catch {
      report("Appearance applies to this page. This choice could not be saved.");
    }
  };
  // A button cycles through the choices; a select reports its own value.
  const cycle = () => {
    const current = choices.has(control.value) ? control.value : "system";
    control.value = order[(order.indexOf(current) + 1) % order.length];
    change();
  };
  control.addEventListener("change", change);
  if (control.tagName === "BUTTON") control.addEventListener("click", cycle);
  return () => { control.removeEventListener("change", change); control.removeEventListener("click", cycle); };
}

if (typeof document !== "undefined") {
  mountAppearance({
    root: document.documentElement,
    control: document.getElementById("appearance"),
    notice: document.getElementById("appearance-notice"),
    lightMeta: document.getElementById("theme-color-light"),
    darkMeta: document.getElementById("theme-color-dark"),
    storage: () => window.localStorage
  });
}
