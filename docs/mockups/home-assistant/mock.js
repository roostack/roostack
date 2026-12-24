// The mock-ups' switch: which step, and light or dark.
(() => {
  const q = new URLSearchParams(location.search), s = q.get("s") || "where", mode = q.get("m") || "light";
  document.documentElement.dataset.mode = mode;
  const steps = { where: "1 Where", nowifi: "1b On Wi-Fi", setup: "2 Set up", ready: "3 Ready", page: "4 Its page", public: "5 Make public", device: "Own device" };
  document.addEventListener("DOMContentLoaded", () => {
    for (const el of document.querySelectorAll("[data-s]")) el.hidden = el.dataset.s !== s;
    for (const a of document.querySelectorAll('main a[href^="?"]')) a.href += `&m=${mode}`;
    const bar = document.createElement("nav");
    bar.className = "mock-bar"; bar.setAttribute("aria-label", "Mock-ups");
    const add = (step, m, name, here) => {
      const a = document.createElement("a");
      a.href = `?s=${step}&m=${m}`; a.textContent = name;
      if (here) a.setAttribute("aria-current", "page");
      bar.append(a);
    };
    for (const [k, name] of Object.entries(steps)) add(k, mode, name, k === s);
    add(s, mode === "dark" ? "light" : "dark", mode === "dark" ? "Light" : "Dark");
    document.body.append(bar);
  });
})();
