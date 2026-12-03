// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// End to end against a running Kemi (with devices, e.g. from fleetgen): the
// bridge and two controllers on a simulated Matter network (matter.js
// NetworkSimulator; the real Matter transport needs IPv6). The first
// controller plays the HEMS (control fabric), the second another ecosystem.
//
//   KEMI_E2E_URL=http://127.0.0.1:8080 KEMI_E2E_MATTER_KEY=km_... \
//   KEMI_E2E_HEMS_KEY=... node --test dist/test/e2e-kemi.js
//
// Skipped without KEMI_E2E_URL.

import assert from "node:assert/strict";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import {
    Crypto,
    Entropy,
    Environment,
    FabricId,
    MemoryStorageDriver,
    MockStorageService,
    Network,
    NetworkSimulator,
    Seconds,
    ServerNode,
    StandardCrypto,
    VendorId,
} from "@matter/main";
import { EnergyEvseClient } from "@matter/main/behaviors/energy-evse";
import { ElectricalPowerMeasurementClient } from "@matter/main/behaviors/electrical-power-measurement";
import { Status, StatusResponseError } from "@matter/main/types";
import { startApp } from "../src/app.js";

const url = process.env.KEMI_E2E_URL;
const matterKey = process.env.KEMI_E2E_MATTER_KEY ?? "";
const hemsKey = process.env.KEMI_E2E_HEMS_KEY ?? "";

const quiet = { info: (m: string) => console.log(`  bridge: ${m}`), warn: (m: string) => console.log(`  bridge WARN: ${m}`) };

function host(sim: NetworkSimulator, name: string, index: number) {
    // a fresh environment: services (mDNS, transport) come from the simulated network
    const env = new Environment(name);
    const crypto = new StandardCrypto();
    env.set(Entropy, crypto);
    env.set(Crypto, crypto);
    env.set(Network, sim.addHost(index));
    new MockStorageService(env, () => new MemoryStorageDriver({}));
    return env;
}

async function controller(sim: NetworkSimulator, name: string, index: number, fabricId: number, vendor: number) {
    const node = await ServerNode.create({
        id: name,
        environment: host(sim, name, index),
        controller: { adminFabricId: FabricId(fabricId), adminVendorId: VendorId(vendor) },
        commissioning: { enabled: false },
    } as any);
    await node.start();
    return node;
}

async function kemi(path: string, init?: RequestInit & { key?: string }) {
    const res = await fetch(new URL(path, url), {
        ...init,
        headers: { "X-API-Key": init?.key ?? hemsKey, "Content-Type": "application/json" },
    });
    return { status: res.status, body: await res.json().catch(() => undefined) as any };
}

const sleep = (ms: number) => new Promise(r => setTimeout(r, ms));

async function until<T>(what: string, f: () => Promise<T | undefined> | T | undefined, ms = 15000): Promise<T> {
    const end = Date.now() + ms;
    for (;;) {
        const v = await f();
        if (v !== undefined && v !== false) return v as T;
        if (Date.now() > end) throw new Error(`timeout: ${what}`);
        await sleep(250);
    }
}

async function expectStatus(p: Promise<unknown>, code: Status) {
    try {
        await p;
    } catch (e) {
        assert.ok(StatusResponseError.is(e, code), `expected status ${Status[code]}, got ${(e as Error).message}`);
        return (e as Error).message;
    }
    assert.fail(`expected status ${Status[code]}, the command succeeded`);
}

test("kemi-matter against a running Kemi", { skip: !url, timeout: 240_000 }, async () => {
    const sim = new NetworkSimulator();
    const dir = mkdtempSync(join(tmpdir(), "kemi-matter-"));
    const closers: Array<() => Promise<unknown>> = [];
    const app = await startApp({
        kemiUrl: url!,
        kemiKey: matterKey,
        statePath: join(dir, "kemi-bridge.json"),
        environment: host(sim, "bridge", 1),
        control: { graceMs: 1500 },
        pollMs: 500,
        listMs: 3000,
        log: quiet,
    });
    try {
        const { passcode, discriminator } = app.state.data.commissioning!;

        // --- the HEMS commissions first: it becomes the control fabric
        const hems = await controller(sim, "hems", 2, 1, 0xfff1);
        closers.push(() => hems.close());
        const peerA = await hems.peers.commission({ passcode, discriminator, timeout: Seconds(90) } as any);
        await until("control fabric recorded", () => app.state.data.control);
        assert.equal(app.state.data.control!.fabricIndex, 1);

        // the EVSE endpoints appear (one per Kemi device)
        const list = (await kemi("/v1/devices")).body.devices as Array<{ device_id: string; charging: boolean }>;
        assert.ok(list.length > 0, "Kemi has devices");
        const target = list.find(d => d.charging) ?? list[0];
        const evseOf = async (peer: typeof peerA) =>
            until("EVSE endpoint for " + target.device_id, () => {
                for (const ep of peer.endpoints) {
                    const b = (ep.state as any).bridgedDeviceBasicInformation;
                    if (b?.serialNumber === target.device_id.slice(0, 32) && (ep.state as any).energyEvse) return ep;
                }
                return undefined;
            }, 30000);
        const epA = await evseOf(peerA);
        console.log(`  ${target.device_id}: endpoint ${epA.number}`);

        // reads
        const evse = () => epA.stateOf(EnergyEvseClient);
        await until("state read", () => evse().state !== undefined && evse().state !== null ? true : undefined);
        const view = (await kemi(`/v1/devices/${target.device_id}`)).body;
        assert.equal(Number(evse().circuitCapacity), view.station_max_a * 1000);
        console.log(`  state ${evse().state}, supply ${evse().supplyState}, max ${evse().maximumChargeCurrent} mA, ` +
            `session ${evse().sessionId}, energy ${evse().sessionEnergyCharged} mWh, ` +
            `power ${epA.stateOf(ElectricalPowerMeasurementClient).activePower} mW`);
        if (target.charging) assert.equal(evse().state, 3); // PluggedInCharging

        // --- control from the HEMS fabric: a limit in Kemi with the bridge's key
        const cmdA = epA.commandsOf(EnergyEvseClient);
        await cmdA.enableCharging({ chargingEnabledUntil: null, minimumChargeCurrent: 6000, maximumChargeCurrent: 10000 });
        const lim = await until("limit in Kemi", async () => {
            const v = (await kemi(`/v1/devices/${target.device_id}`)).body;
            return v.live?.limit_a === 10 ? v.live : undefined;
        });
        assert.equal(lim.limit_source, "matter");
        await until("maximumChargeCurrent 10 A", () => Number(evse().maximumChargeCurrent) === 10000 || undefined);
        console.log(`  EnableCharging 10 A: Kemi limit ${lim.limit_a} A from "${lim.limit_source}", command ${lim.command_id}`);

        // below Kemi's floor and Disable: Kemi refuses, the status says why
        console.log(`  4 A: ${await expectStatus(cmdA.enableCharging({ chargingEnabledUntil: null, minimumChargeCurrent: 0, maximumChargeCurrent: 4000 }), Status.ConstraintError)}`);
        console.log(`  Disable: ${await expectStatus(cmdA.disable(), Status.InvalidInState)}`);

        // --- a second ecosystem joins through the HEMS (multi-admin): reads only
        const win = await peerA.openEnhancedCommissioningWindow(Seconds(180));
        const other = await controller(sim, "other", 3, 2, 0xfff2);
        closers.push(() => other.close());
        const peerB = await other.peers.commission({ passcode: win.passcode, discriminator: win.discriminator, timeout: Seconds(90) } as any);
        await sleep(500);
        assert.equal(app.state.data.control!.fabricIndex, 1, "control stays with the HEMS");
        const epB = await evseOf(peerB);
        assert.equal(Number(epB.stateOf(EnergyEvseClient).maximumChargeCurrent), 10000, "the other fabric reads");
        console.log(`  other fabric: ${await expectStatus(epB.commandsOf(EnergyEvseClient).enableCharging({ chargingEnabledUntil: null, minimumChargeCurrent: 6000, maximumChargeCurrent: 16000 }), Status.UnsupportedAccess)}`);
        console.log(`  other fabric Disable: ${await expectStatus(epB.commandsOf(EnergyEvseClient).disable(), Status.UnsupportedAccess)}`);

        // --- last writer wins: the HEMS sets a limit through /v1
        if (hemsKey) {
            const r = await kemi(`/v1/devices/${target.device_id}/limit`, { method: "POST", body: JSON.stringify({ limit_a: 8, duration_s: 600 }) });
            assert.equal(r.status, 202);
            await until("bridge drops its request", () => app.state.device(target.device_id).desired === null || undefined);
            await until("maximumChargeCurrent 8 A", () => Number(evse().maximumChargeCurrent) === 8000 || undefined);
            console.log(`  /v1 limit 8 A: Matter request dropped, maximumChargeCurrent ${evse().maximumChargeCurrent} mA`);

            // back to the station maximum through Matter
            await cmdA.enableCharging({ chargingEnabledUntil: null, minimumChargeCurrent: 6000, maximumChargeCurrent: 80000 });
            await until("limit cleared", async () => {
                const v = (await kemi(`/v1/devices/${target.device_id}`)).body;
                return (v.limit == null && v.live?.command_id == null) || undefined;
            });
            console.log(`  EnableCharging at the station maximum: Kemi limit cleared`);
        }

        // --- a timed enable: a limit whose duration ends at chargingEnabledUntil
        const untilUnix = Math.floor(Date.now() / 1000) + 300;
        await cmdA.enableCharging({ chargingEnabledUntil: untilUnix, minimumChargeCurrent: 6000, maximumChargeCurrent: 12000 });
        const timed = await until("timed limit", async () => {
            const v = (await kemi(`/v1/devices/${target.device_id}`)).body;
            return v.live?.limit_a === 12 ? v.live : undefined;
        });
        const left = (Date.parse(timed.limit_until) - Date.now()) / 1000;
        assert.ok(left > 280 && left <= 301, `limit ends at chargingEnabledUntil (${left} s left)`);
        await until("chargingEnabledUntil", () => evse().chargingEnabledUntil === untilUnix || undefined);
        console.log(`  timed EnableCharging: 12 A for ${Math.round(left)} s`);

    } finally {
        for (const c of closers.reverse()) await c().catch(() => undefined);
        await app.close();
    }
});
