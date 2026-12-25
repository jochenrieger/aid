// Hides cookie and consent dialogs and their backdrop for one picture. It
// presses nothing, so no consent is given or refused.
(() => {
  const words = /cookie|consent|einwilligung|datenschutzeinstellung|privacy settings/i, all = [];
  const walk = root => { for (const e of root.querySelectorAll("*")) { if (all.length >= 50000) return; all.push(e); if (e.shadowRoot) walk(e.shadowRoot); } };
  walk(document);
  const layer = e => {
    const s = getComputedStyle(e);
    return s.display !== "none" && s.visibility !== "hidden"
      && (s.position === "fixed" || s.position === "sticky" || e.matches("dialog[open],[role=dialog],[aria-modal=true]"));
  };
  const text = e => (e.shadowRoot ? e.shadowRoot.textContent : "") + e.textContent;
  const controls = "button,a,input,[role=button]";
  const hide = e => e.style.setProperty("display", "none", "important");
  const layers = all.filter(e => e !== document.body && e !== document.documentElement && layer(e));
  const dialogs = layers.filter(e => !e.matches("header,nav,main") && text(e).length < 6000 && words.test(text(e))
    && (e.querySelector(controls) || e.shadowRoot?.querySelector(controls)));
  dialogs.forEach(hide);
  if (dialogs.length) for (const e of layers) {
    const r = e.getBoundingClientRect();
    if (r.width >= innerWidth * .95 && r.height >= innerHeight * .95 && !text(e).trim() && !e.querySelector("img,video,canvas,svg")) hide(e);
  }
  return dialogs.length;
})()
