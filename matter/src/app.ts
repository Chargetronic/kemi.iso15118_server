// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Builds and starts the bridge node. main.ts reads the environment; tests pass
// their own Matter environment (a simulated network) and Kemi address.

import { randomInt } from "node:crypto";
import { Endpoint, Environment, ServerNode, VendorId } from "@matter/main";
import { AggregatorEndpoint } from "@matter/main/endpoints";
import { Bridge } from "./bridge.js";
import { Control, ControlOptions, defaultControlOptions, Logger } from "./control.js";
import { KemiApi } from "./kemi.js";
import { BridgeState } from "./state.js";

// Passcodes the Matter core specification forbids (§ 5.1.7.1).
export const INVALID_PASSCODES = new Set([0, 11111111, 22222222, 33333333, 44444444, 55555555, 66666666, 77777777,
    88888888, 99999999, 12345678, 87654321]);

export function newPasscode(): number {
    for (;;) {
        const p = randomInt(1, 99999999);
        if (!INVALID_PASSCODES.has(p)) return p;
    }
}

export interface AppOptions {
    kemiUrl: string;
    kemiKey: string;
    statePath: string; // the bridge's JSON state
    environment?: Environment; // default: Environment.default
    port?: number;
    passcode?: number;
    discriminator?: number;
    vendorId?: number;
    productId?: number;
    nodeLabel?: string;
    serial?: string;
    control?: Partial<ControlOptions>;
    pollMs?: number;
    listMs?: number;
    log: Logger;
}

export interface App {
    node: ServerNode;
    bridge: Bridge;
    control: Control;
    state: BridgeState;
    close(): Promise<void>;
}

export async function startApp(o: AppOptions): Promise<App> {
    const log = o.log;
    const state = new BridgeState(o.statePath).load();
    if (!state.data.commissioning) {
        state.data.commissioning = { passcode: newPasscode(), discriminator: randomInt(0, 4096) };
        state.save();
    }
    if (!state.data.uniqueId) {
        state.data.uniqueId = "kemi-" + randomInt(0, 2 ** 47).toString(16);
        state.save();
    }
    const passcode = o.passcode ?? state.data.commissioning.passcode;
    const discriminator = o.discriminator ?? state.data.commissioning.discriminator;
    if (INVALID_PASSCODES.has(passcode) || passcode < 1 || passcode > 99999998) throw new Error("not a valid Matter passcode");

    const kemi = new KemiApi(o.kemiUrl, o.kemiKey);
    const copt = { ...defaultControlOptions, ...o.control };
    const control = new Control(kemi, state, log, copt);

    const node = await ServerNode.create({
        id: "kemi-matter",
        ...(o.environment ? { environment: o.environment } : {}),
        network: { port: o.port ?? 5540 },
        commissioning: { passcode, discriminator },
        productDescription: { name: "Kemi", deviceType: AggregatorEndpoint.deviceType },
        basicInformation: {
            vendorName: "Chargetronic",
            vendorId: VendorId(o.vendorId ?? 0xfff1), // the test vendor: development only
            productName: "Kemi EV charging bridge",
            productLabel: "Kemi",
            nodeLabel: o.nodeLabel ?? "Kemi",
            productId: o.productId ?? 0x8000,
            serialNumber: o.serial ?? "kemi-bridge",
            uniqueId: state.data.uniqueId!,
            softwareVersion: 1,
            softwareVersionString: "0.1.0",
        },
    });

    // fabrics: with the "first" policy the first one commissioned controls
    const fabricInfo = (index: number) => {
        const f = node.state.operationalCredentials.fabrics.find(f => f.fabricIndex === index);
        return f
            ? { fabricIndex: index, fabricId: BigInt(f.fabricId).toString(16), vendorId: Number(f.vendorId) }
            : undefined;
    };
    node.events.commissioning.fabricsChanged.on((index, action) => {
        if (action === "deleted") {
            control.fabricRemoved(Number(index));
        } else if (action === "added") {
            const f = fabricInfo(Number(index));
            if (f) control.fabricAdded(f);
        }
    });

    const aggregator = new Endpoint(AggregatorEndpoint, { id: "aggregator" });
    await node.add(aggregator);
    const bridge = new Bridge(aggregator, kemi, control, state, log, {
        pollMs: o.pollMs ?? 2000,
        listMs: o.listMs ?? 15000,
    });

    await node.start();
    // a node commissioned while no control was recorded (e.g. policy was none)
    if (copt.policy === "first" && !state.data.control) {
        const fabrics = [...node.state.operationalCredentials.fabrics].sort((x, y) => x.fabricIndex - y.fabricIndex);
        const f = fabrics.length ? fabricInfo(fabrics[0].fabricIndex) : undefined;
        if (f) control.fabricAdded(f);
    }

    const c = state.data.control;
    log.info(c ? `control fabric ${c.fabricIndex} (fabric id ${c.fabricId})` : `no control fabric (policy ${copt.policy})`);
    if (!node.state.commissioning.commissioned) {
        const codes = node.state.commissioning.pairingCodes;
        log.info(`not commissioned; manual pairing code ${codes.manualPairingCode}, QR ${codes.qrPairingCode}`);
    }

    let closed = false;
    const close = async () => {
        if (closed) return;
        closed = true;
        bridge.stop();
        await node.close();
    };

    // Kemi may start after the bridge
    void (async () => {
        while (!closed) {
            try {
                await bridge.start();
                return;
            } catch (e: any) {
                log.warn(`Kemi API not ready (${e.message}); retrying in 5 s`);
                await new Promise(r => setTimeout(r, 5000));
            }
        }
    })();

    return { node, bridge, control, state, close };
}
