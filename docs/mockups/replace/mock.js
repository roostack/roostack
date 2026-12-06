// The mock-ups' switch: the pages, and light or dark.
(() => {
  const pages = [
    ["servers.html", "1 Servers"], ["add.html", "2 Add it"], ["plan.html", "3 Plan"], ["libraries.html", "3b Libraries"], ["store.html", "3c Backup store"], ["guests.html", "3d Other labs"], ["progress.html", "4 Moving"],
    ["done.html", "5 Remove"]];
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
