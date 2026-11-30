// The mock-ups' switch: the pages, and light or dark.
(() => {
  const pages = [
    ["servers.html", "1 Servers"], ["hand-over.html", "2 Getting ready"], ["moving.html", "3 Moving"],
    ["done.html", "4 Done"], ["not-finished.html", "5 Didn't finish"]];
  const here = location.pathname.split("/").pop() || pages[0][0];
  const bar = document.createElement("nav");
  bar.className = "mock-bar";
  bar.setAttribute("aria-label", "Mock-ups");
  for (const [href, name] of pages) {
    const a = document.createElement("a");
    a.href = href + location.search; a.textContent = name;
    if (href === here) a.setAttribute("aria-current", "page");
    bar.append(a);
  }
  const mode = new URLSearchParams(location.search).get("m");
  if (mode) document.documentElement.dataset.mode = mode;
  const b = document.createElement("button");
  b.textContent = mode === "dark" ? "Light" : "Dark";
  b.onclick = () => { location.search = "?m=" + (mode === "dark" ? "light" : "dark"); };
  bar.append(b);
  document.body.append(bar);
})();
