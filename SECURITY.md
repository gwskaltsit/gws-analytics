# Security Policy

## Reporting a vulnerability

**Do not open public issues for security vulnerabilities.**

Report privately via GitHub Security Advisories
(repo → Security → *Report a vulnerability*) or email the maintainer.
Include: affected component, reproduction steps, and impact. We aim to
acknowledge within a few days.

## Security model (what to keep in mind when reviewing)

GWS is designed so that **security rests on secrets, not on code obscurity**
(Kerckhoffs's principle) — the source being public does not weaken it.

- Each user's data is encrypted under a key derived from their **API key**
  (Argon2id → per-user KEK → AES-256-GCM DEK, envelope encryption).
- The server stores only the **Argon2id hash** of API keys, never the raw key.
- `master.secrets` (KEK + per-install salt) encrypts only the user list and
  sessions; it **cannot decrypt user data** without each user's API key
  (`dek.enc` is wrapped by the user-derived KEK, not the master KEK).
- Platform credentials are **masked** on every API response; raw secrets never
  leave the server through the API.

### Out of scope
- Compromise of the host the instance runs on (full root access can capture
  keys as they are used — inherent to any server-side crypto). Mitigations are
  operational (host hardening), see deployment docs.
- Loss of a user's own API key (by design, lost key = unrecoverable data).

### In scope (examples)
- Auth bypass, returning raw credentials, decrypting another user's data,
  IDOR/cross-tenant access, injection, secret leakage in logs/responses.

## Hardening

Operators should follow the deployment hardening checklist (systemd sandbox,
file-integrity monitoring, SSH hardening, reverse-proxy that does not log
secrets, `master.secrets` via systemd `LoadCredential`, encrypted offsite
backups separate from `master.secrets`).
