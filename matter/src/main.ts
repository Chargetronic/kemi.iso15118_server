#!/usr/bin/env node
// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// kemi-matter: Kemi's chargers as Matter EVSEs behind one bridge node.
// Reads and commands through the Kemi /v1 API with its own key; only the
// control fabric (the HEMS, by default the first to commission) may command.
// Settings: see docs/matter.md.

import { join } from "node:path";
import { Environment } from "@matter/main";
import { startApp } from "./app.js";
import { Logger } from "./control.js";

const env = process.env;
const num = (name: string): number | undefined => {
    const v = env[name];
    if (v === undefined || v === "") return undefined;
    const n = Number(v);
    if (!Number.isFinite(n)) throw new Error(`${name}: not a number`);
    return n;
};

const log: Logger = {
    info: (m, ...a) => console.log(`${new Date().toISOString()} INFO kemi-matter: ${m}`, ...a),
    warn: (m, ...a) => console.warn(`${new Date().toISOString()} WARN kemi-matter: ${m}`, ...a),
};

async function main() {
    const kemiKey = env.KEMI_MATTER_API_KEY;
    if (!kemiKey) throw new Error("KEMI_MATTER_API_KEY is required (a Kemi key with read and control rights)");
    const storage = env.MATTER_STORAGE_PATH || "/data/matter";
    Environment.default.vars.set("storage.path", storage);
    const policy = env.MATTER_CONTROL || "first";
    if (policy !== "first" && policy !== "none") throw new Error("MATTER_CONTROL: first or none");

    const app = await startApp({
        kemiUrl: env.KEMI_API_URL || "http://127.0.0.1:8080",
        kemiKey,
        statePath: join(storage, "kemi-bridge.json"),
        port: num("MATTER_PORT"),
        passcode: num("MATTER_PASSCODE"),
        discriminator: num("MATTER_DISCRIMINATOR"),
        vendorId: num("MATTER_VENDOR_ID"),
        productId: num("MATTER_PRODUCT_ID"),
        nodeLabel: env.MATTER_NODE_LABEL,
        serial: env.MATTER_SERIAL,
        control: { policy, ...(num("MATTER_LIMIT_HOLD_S") ? { holdS: num("MATTER_LIMIT_HOLD_S") } : {}) },
        pollMs: num("MATTER_POLL_MS"),
        listMs: num("MATTER_LIST_MS"),
        log,
    });

    const shutdown = async () => {
        await app.close();
        process.exit(0);
    };
    process.on("SIGTERM", shutdown);
    process.on("SIGINT", shutdown);
}

main().catch(e => {
    log.warn(e?.stack ?? String(e));
    process.exit(1);
});
