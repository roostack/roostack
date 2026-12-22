// The mock-ups' switch: the page and its state, and light or dark.
(() => {
  const q = new URLSearchParams(location.search), here = location.pathname.split("/").pop();
  const r = q.get("r") || "self", p = q.get("p") || "1", mode = q.get("m") || "light";
  document.documentElement.dataset.mode = mode;
  const items = [["add.html", "r", "ok", "Add: HTTP"], ["add.html", "r", "self", "Add: own certificate"], ["add.html", "r", "none", "Add: no answer"],
    ["page.html", "p", "1", "Page: public"], ["page.html", "p", "0", "Page: private"]];
  document.addEventListener("DOMContentLoaded", () => {
    for (const el of document.querySelectorAll("[data-r]")) el.hidden = el.dataset.r !== r;
    for (const el of document.querySelectorAll("[data-p]")) el.hidden = el.dataset.p !== p;
    const url = document.querySelector("[name=target]");
    if (url) url.value = { ok: "http://192.168.1.20:8111", self: "https://192.168.1.20:5001", none: "http://192.168.1.21:8080" }[r];
    const bar = document.createElement("nav");
    bar.className = "mock-bar"; bar.setAttribute("aria-label", "Mock-ups");
    for (const [page, k, v, name] of items) {
      const a = document.createElement("a");
      a.href = `${page}?${k}=${v}&m=${mode}`; a.textContent = name;
      if (page === here && v === (k === "r" ? r : p)) a.setAttribute("aria-current", "page");
      bar.append(a);
    }
    const b = document.createElement("button");
    b.textContent = mode === "dark" ? "Light" : "Dark";
    b.onclick = () => { q.set("m", mode === "dark" ? "light" : "dark"); location.search = q; };
    bar.append(b); document.body.append(bar);
  });
})();
