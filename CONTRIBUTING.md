# Contributing

Thank you for your interest in contributing. Security vulnerabilities are
never reported in public: follow [SECURITY.md](SECURITY.md).

Kemi shares its engine with Imatra
(https://github.com/chargetronic/imatra.iso15118_server). A fix to the shared
packages (`internal/secc`, `internal/exi`, `internal/evexi`, `internal/tunnel`,
`internal/events`, `internal/rules`, `internal/control`, `internal/metrics`)
is best proposed to Imatra first; it is carried over to Kemi by hand and
recorded in [docs/provenance.md](docs/provenance.md).

## How to contribute a fix or a change

1. For anything larger than a small fix, open an issue first and describe the
   problem and the proposed approach; a change to a contract (the device
   protocol, `/v1`, the events, the settings) needs agreement in the issue
   before the pull request.
2. Fork the repository, create a branch, make the change with tests and
   documentation.
3. Sign off every commit (DCO, below).
4. Open a pull request against `main`. CI must be green.

## Developer Certificate of Origin

The project uses the [Developer Certificate of Origin 1.1](https://developercertificate.org/)
instead of a CLA. Every commit carries a line

```
Signed-off-by: Your Name <your.email@example.org>
```

with your real name — added by `git commit -s`. By signing off you certify
that you have the right to submit the change under the project's licence.
Pull requests with commits without a sign-off are not merged; CI checks it.

## Contributions made with AI assistants

You may use AI assistants to write code, tests or documentation. The person
who signs off the commit is its author: by the sign-off they certify the DCO
for the whole change, have reviewed and understood it, and answer for it in
review. An assistant is never the author or the signer of a commit. Naming
it in a `Co-Authored-By:` trailer is welcome but not required.

## Licence and file headers

The project is licensed under the [Apache License 2.0](LICENSE); contributions
are accepted under the same licence. Every source file starts with an SPDX
header in its comment syntax:

```
// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.
```

`scripts/check-headers.sh` (CI) checks it. A new dependency needs a licence
compatible with Apache-2.0 and an entry in [THIRD_PARTY.md](THIRD_PARTY.md).

## Development

Go 1.27 with cgo and [libcbv2g](https://github.com/EVerest/libcbv2g) v0.3.2
(see `Dockerfile` or `.github/workflows/ci.yml` for the build):

```sh
gofmt -l .        # must print nothing
go vet ./...
go test -count=1 ./...
```

Matter bridge (Node.js 22): `cd matter && npm ci && npm test`.

The whole image: `docker compose build`; the bench checks: `deploy/bench/bench.sh`
([docs/bench.md](docs/bench.md)).

## Coding style

* Go: `gofmt`, `go vet`; errors returned, not logged and swallowed.
* Comments and documentation in English; explain *why*, not *what*.
* Every behaviour change comes with a test; every new setting with
  documentation (`.env.example`).
* Never commit secrets, keys or real host names; CI runs a secret scan on the
  whole history.
