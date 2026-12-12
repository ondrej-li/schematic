# Security Policy

## Supported Versions

During pre-1.0 development, security fixes are applied to the latest minor release on `main`.

| Version | Supported |
| :--- | :--- |
| `main` / latest `v0.x` | Yes |
| Older releases | No |

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues.**

Instead, please report them privately using GitHub's **Private Vulnerability Reporting** ("Security" tab -> "Report a vulnerability").

When reporting a vulnerability, please include:
- A clear description of the issue and potential impact (e.g., SQL injection in DDL generation, advisory lock bypass, unintended destructive execution).
- Minimal steps to reproduce (OpenAPI spec snippet, database engine & version, CLI flags or Go snippet).
- Any suggested fix or mitigation if known.

### Response Timeline

- **Acknowledgment:** Within 72 hours.
- **Triage & Fix Plan:** Within 7 days.
- **Coordinated Disclosure:** We will work with reporters to verify fixes and publish a security advisory upon release.
