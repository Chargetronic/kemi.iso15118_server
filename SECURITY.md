# Security policy

## Supported versions

Security fixes go into the latest version; this table is updated with every
release.

| Version | Supported |
|---|---|
| 0.1.0-preview.1 | yes (pre-release) |

## Reporting a vulnerability

Please do **not** report vulnerabilities in public issues, discussions or pull
requests.

* Preferred: GitHub private vulnerability reporting — the **Report a
  vulnerability** button on the repository's *Security* tab.
* Or e-mail the project lead at cto@chargetronic.fi with the subject
  `SECURITY: Kemi: <short description>`.

Please include what is affected (component, version or commit, configuration
such as `PKI_MODE`), how to reproduce it, and what an attacker gains. Do not
test against installations you do not operate.

## What happens next

| Step | Target |
|---|---|
| Acknowledgement of the report | within 5 working days |
| First assessment (accepted or declined, severity) | within 10 working days |
| Fix or mitigation for an accepted report | as fast as the severity requires; disclosure is coordinated with the reporter, by default no later than 90 days after the report |

Accepted reports get a GitHub security advisory and, where applicable, a CVE.
A fix in code that Kemi shares with Imatra
(https://github.com/chargetronic/imatra.iso15118_server) is made in both.

## Scope

In scope: the code in this repository — the kemi process (engine, local API,
projector, store), its broker configuration and PKI scripts, the Matter
bridge, the fleet generator — and the defaults in `compose.yml` and
`.env.example`.

Out of scope: third-party components (report them upstream), the HEMS that
hosts Kemi, the service layer and device firmware not in this repository.

## Hardening notes

* Kemi is for the home network. The local API (`KEMI_API_ADDR`, :8080) is plain
  HTTP with a key per client: do not expose it outside the home network; put
  it behind the HEMS's own TLS if the HEMS talks to it over an untrusted link.
* Devices reach the broker on 8883 with TLS and a client certificate only.
* Keep the `kemi-data` volume private: it holds the CA key (own PKI mode), the
  API keys and the session data.
* Use API keys with the least rights needed (`kemi keys create … --rights`).
* The Matter bridge accepts control only from the HEMS's fabric; other fabrics
  read (docs/matter.md).

## EU Cyber Resilience Act

The software is intended for use in commercial activities. Salute Solutions
Oy (Chargetronic) acts as its open-source software steward and handles
reports as described above.
