// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// The bridge's own small state, kept next to the Matter storage as one JSON
// file: which fabric controls, Matter session counters, cumulative energy, and
// the limits the control fabric asked for (to renew them in Kemi).

import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";

export interface ControlFabric {
    fabricIndex: number;
    fabricId: string; // hex, for the log and the status line
    vendorId: number;
    since: string;
}

// A limit the control fabric asked for through EnableCharging.
export interface Desired {
    limitA: number | null; // null: no limit (the station maximum)
    untilUnixS: number | null; // chargingEnabledUntil; null: no end
    commandId: number | null; // Kemi's command id of the last renewal
    expiresMs: number | null; // when that Kemi limit runs out
}

export interface DeviceRecord {
    sessionCounter: number;
    sessionKey: string | null;
    energyBaseMwh: number; // energy of finished sessions
    lastSessionMwh: number;
    desired: Desired | null;
}

export interface BridgeStateData {
    // generated at the first start unless set in the environment
    commissioning?: { passcode: number; discriminator: number };
    uniqueId?: string; // BasicInformation.UniqueID of the bridge

    control: ControlFabric | null;
    devices: Record<string, DeviceRecord>;
}

export class BridgeState {
    data: BridgeStateData = { control: null, devices: {} };

    constructor(private readonly path: string) {}

    load(): this {
        try {
            const d = JSON.parse(readFileSync(this.path, "utf8")) as Partial<BridgeStateData>;
            this.data = { commissioning: d.commissioning, uniqueId: d.uniqueId, control: d.control ?? null, devices: d.devices ?? {} };
        } catch (e: any) {
            if (e?.code !== "ENOENT") throw e;
        }
        return this;
    }

    save() {
        mkdirSync(dirname(this.path), { recursive: true });
        const tmp = `${this.path}.tmp`;
        writeFileSync(tmp, JSON.stringify(this.data, null, 1));
        renameSync(tmp, this.path);
    }

    device(id: string): DeviceRecord {
        let r = this.data.devices[id];
        if (!r) {
            r = { sessionCounter: 0, sessionKey: null, energyBaseMwh: 0, lastSessionMwh: 0, desired: null };
            this.data.devices[id] = r;
        }
        return r;
    }

    // Follows the plug-in identity Kemi reports: a new one starts a new Matter
    // session (SessionID + 1); the energy of the one before goes to the base.
    // Returns true when a new session started.
    trackSession(id: string, key: string | null, energyMwh: number | null): boolean {
        const r = this.device(id);
        if (key === r.sessionKey) {
            if (energyMwh != null) r.lastSessionMwh = energyMwh;
            return false;
        }
        r.energyBaseMwh += r.lastSessionMwh;
        r.lastSessionMwh = energyMwh ?? 0;
        r.sessionKey = key;
        if (key === null) return false;
        r.sessionCounter = (r.sessionCounter + 1) >>> 0;
        return true;
    }

    cumulativeMwh(id: string): number {
        const r = this.device(id);
        return r.energyBaseMwh + r.lastSessionMwh;
    }
}
