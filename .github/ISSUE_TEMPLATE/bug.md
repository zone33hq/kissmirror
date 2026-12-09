---
name: Something does not work
about: A client fails through KissMirror, or KissMirror does something it should not.
labels: bug
---

**What you ran**
The client and its version (`pip --version`, `docker version`, …), the command,
and the repo it went through.

**What happened**
The client's error, and KissMirror's log lines for the request (one JSON line
per request; `"level":"WARN"` and `"ERROR"` lines around it help most).

**What you expected**

**Your setup**
- `kissmirror version`:
- How it runs (binary, container, package):
- The repo's part of `kissmirror.yaml` (secrets removed; `kissmirror config show` redacts them):
