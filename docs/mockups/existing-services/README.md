# Existing services: mock-ups (2026-12-22)

For [docs/archive/EXISTING-SERVICES-PLAN.md](../../archive/EXISTING-SERVICES-PLAN.md), before building. They use the real stylesheets, so open them through a web server at the repo root:

```sh
python3 -m http.server 8791 --bind 127.0.0.1
```

then <http://127.0.0.1:8791/docs/mockups/existing-services/add.html>. The switch at the bottom right changes page and light or dark.

- **add.html:** adding an existing service. **Check** shows what the server found; its three results are in the switch (`?r=ok`, `?r=self`, `?r=none`).
- **page.html:** its page, public with the lab's sign-in off (`?p=1`), or private (`?p=0`).
