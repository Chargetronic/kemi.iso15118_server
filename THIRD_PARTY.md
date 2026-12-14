# Third-party components

Kemi is licensed under the Apache License 2.0. It uses the components below;
each keeps its own licence. Versions: `go.mod` and the Dockerfile.

## Linked into the binary

| Component | Used for | Licence |
|---|---|---|
| [libcbv2g](https://github.com/EVerest/libcbv2g) (EVerest, LF Energy) | EXI codec of ISO 15118-2 / DIN 70121 (static) | Apache-2.0 |
| [github.com/mattn/go-sqlite3](https://github.com/mattn/go-sqlite3) | SQLite driver; bundles the SQLite amalgamation | MIT (SQLite: public domain) |
| [github.com/eclipse/paho.mqtt.golang](https://github.com/eclipse/paho.mqtt.golang) | MQTT client | EPL-2.0 or EDL-1.0 |
| [github.com/gorilla/websocket](https://github.com/gorilla/websocket) | dependency of the MQTT client | BSD-2-Clause |
| golang.org/x/net, golang.org/x/sync | dependencies of the MQTT client | BSD-3-Clause |
| [github.com/mochi-mqtt/server/v2](https://github.com/mochi-mqtt/server) | the built-in broker (`KEMI_BROKER=embedded`) | MIT |
| [github.com/rs/xid](https://github.com/rs/xid) | dependency of the built-in broker | MIT |

This table follows `go.mod`.

## The Matter bridge (`matter/`, a separate image)

| Component | Used for | Licence |
|---|---|---|
| [matter.js](https://github.com/project-chip/matter.js) (`@matter/main`, `general`, `model`, `node`, `nodejs`, `protocol`, `types`) | the Matter stack | Apache-2.0 |
| [@noble/ciphers, curves, hashes, post-quantum](https://github.com/paulmillr) | cryptography for matter.js | MIT |
| Node.js (the image `node:22-bookworm-slim`) | runtime | MIT and others (Node.js licence) |

This table follows `matter/package-lock.json` (production dependencies).

## Run as a separate process (not distributed in this repository)

| Component | Licence |
|---|---|
| Eclipse Mosquitto (the broker; in the image from Debian packages, with mosquitto-clients) | EPL-2.0 or EDL-1.0 |
| OpenSSL (the PKI script; in the image from Debian packages) | Apache-2.0 |
