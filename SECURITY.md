# Security Policy

## Supported Versions

Security fixes are released on the latest `main` branch and published as new minor/patch releases (`v0.1.x`).

| Version | Supported |
| --- | --- |
| Latest release (`v0.1.x`) | Yes |
| Older releases | Please upgrade to latest |

---

## Reporting a Vulnerability

If you discover a security vulnerability in Cobo — especially around OS sandboxing (Seatbelt / Bubblewrap), workspace trust gating, credential storage (`~/.cobo/credentials.json`), SSRF protection (`web_fetch`), or MCP/extension isolation — **please do not open a public GitHub issue**.

Instead, please report it privately using **GitHub Security Advisories**:
- Go to [Security → Advisories → Report a vulnerability](https://github.com/xcfyl/cobo/security/advisories/new)

Please include:
1. A clear description of the issue and affected component.
2. Minimal reproduction steps or proof-of-concept.
3. Affected OS/architecture (`macOS` / `Linux`) and Cobo version (`cobo --version`).

We will acknowledge reports within 48 hours and coordinate a fix and disclosure timeline with you.
