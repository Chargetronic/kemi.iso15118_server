// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Control through Matter, the same command model as /v1:
//   - only the control fabric (the HEMS) may command; every other fabric reads;
//   - EnableCharging is a Kemi limit (A per phase), Disable is a 0 A limit;
//   - the last writer wins: a limit set or cleared through /v1 by anyone else
//     ends what Matter asked for, and the bridge stops renewing it.
// Kemi limits have a duration (up to 24 h); the bridge keeps a Matter request
// without an end alive by renewing it, so if the bridge stops, Kemi falls back
// to the station maximum within MATTER_LIMIT_HOLD_S.

import { KemiApi, KemiError } from "./kemi.js";
import { enableChargingAction, EvseAttributes, KEMI_MIN_A } from "./mapping.js";
import { BridgeState, Desired } from "./state.js";

export type ControlErrorKind = "access" | "constraint" | "state" | "busy";

export class ControlError extends Error {
    constructor(
        readonly kind: ControlErrorKind,
        message: string,
    ) {
        super(message);
    }
}

export interface Logger {
    info(msg: string, ...a: unknown[]): void;
    warn(msg: string, ...a: unknown[]): void;
}

export interface ControlOptions {
    holdS: number; // duration of each Kemi limit the bridge sets
    renewBeforeS: number; // renew when this little is left
    graceMs: number; // how long Kemi's view may lag our own command
    policy: "first" | "none"; // which fabric controls
}

export const defaultControlOptions: ControlOptions = {
    holdS: 3600,
    renewBeforeS: 600,
    graceMs: 15_000,
    policy: "first",
};

export interface EnableRequest {
    chargingEnabledUntil: number | null; // Unix seconds (matter.js converts epoch-s)
    minimumChargeCurrent: number; // mA
    maximumChargeCurrent: number; // mA
}

export interface FabricInfo {
    fabricIndex: number;
    fabricId: string;
    vendorId: number;
}

export class Control {
    private lastCommandMs = new Map<string, number>();
    private fallbackWarned = new Set<string>();

    constructor(
        private readonly kemi: KemiApi,
        private readonly state: BridgeState,
        private readonly log: Logger,
        private readonly opt: ControlOptions = defaultControlOptions,
    ) {}

    // --- the control fabric

    // A fabric was added. With the "first" policy the first one while none is
    // recorded becomes the control fabric (the HEMS commissions the bridge).
    fabricAdded(f: FabricInfo) {
        if (this.opt.policy !== "first" || this.state.data.control) return;
        this.state.data.control = { ...f, since: new Date().toISOString() };
        this.state.save();
        this.log.info(`control fabric: index ${f.fabricIndex}, fabric id ${f.fabricId}, vendor 0x${f.vendorId.toString(16)}`);
    }

    // A fabric was removed; if it was the control fabric, nobody controls until
    // the next one is commissioned (with the "first" policy).
    fabricRemoved(fabricIndex: number) {
        const c = this.state.data.control;
        if (c && c.fabricIndex === fabricIndex) {
            this.state.data.control = null;
            this.state.save();
            this.log.warn(`control fabric ${fabricIndex} removed: Matter control is off until the next commissioning`);
        }
    }

    isControl(fabricIndex: number | undefined): boolean {
        const c = this.state.data.control;
        return fabricIndex !== undefined && c !== null && c.fabricIndex === fabricIndex;
    }

    assertControl(fabricIndex: number | undefined) {
        if (fabricIndex === undefined) return; // local actor (the bridge itself)
        if (!this.isControl(fabricIndex)) {
            throw new ControlError("access", "only the control fabric (the HEMS) may command this EVSE; this fabric reads");
        }
    }

    // --- commands

    async enableCharging(deviceId: string, stationMaxA: number, req: EnableRequest, nowMs: number): Promise<Desired> {
        const max = Number(req.maximumChargeCurrent);
        const min = Number(req.minimumChargeCurrent);
        if (!(max >= 0) || !(min >= 0) || min > max) {
            throw new ControlError("constraint", "minimumChargeCurrent must be 0 .. maximumChargeCurrent");
        }
        let untilUnixS: number | null = null;
        if (req.chargingEnabledUntil !== null && req.chargingEnabledUntil !== undefined) {
            untilUnixS = Number(req.chargingEnabledUntil);
            if (req.chargingEnabledUntil === 0 || untilUnixS * 1000 <= nowMs) {
                // a time in the past or 0 means disabled (§ 9.3.8.4)
                return this.disable(deviceId, nowMs);
            }
        }
        const action = enableChargingAction(max, stationMaxA);
        const desired: Desired = { limitA: null, untilUnixS, commandId: null, expiresMs: null };
        if (action.kind === "clear") {
            await this.kemi.clearLimit(deviceId).catch(e => this.rethrow(e));
        } else {
            desired.limitA = action.limitA;
            await this.apply(deviceId, desired, nowMs);
        }
        this.lastCommandMs.set(deviceId, nowMs);
        this.state.device(deviceId).desired = desired;
        this.state.save();
        return desired;
    }

    // Disable is a 0 A limit: Kemi decides whether it can pause the EV. A Kemi
    // that cannot answers 422 and the command fails with InvalidInState.
    async disable(deviceId: string, nowMs: number): Promise<Desired> {
        const desired: Desired = { limitA: 0, untilUnixS: null, commandId: null, expiresMs: null };
        try {
            await this.apply(deviceId, desired, nowMs);
        } catch (e) {
            if (e instanceof ControlError && e.kind === "constraint") {
                throw new ControlError("state", `Kemi cannot pause charging: ${e.message}`);
            }
            throw e;
        }
        this.lastCommandMs.set(deviceId, nowMs);
        this.state.device(deviceId).desired = desired;
        this.state.save();
        return desired;
    }

    private async apply(deviceId: string, d: Desired, nowMs: number) {
        let holdS = this.opt.holdS;
        if (d.untilUnixS !== null) holdS = Math.min(holdS, Math.max(1, Math.ceil(d.untilUnixS - nowMs / 1000)));
        try {
            const r = await this.kemi.setLimit(deviceId, d.limitA as number, holdS);
            d.commandId = r.command_id;
            d.expiresMs = Date.parse(r.expires_at);
        } catch (e) {
            this.rethrow(e);
        }
    }

    private rethrow(e: unknown): never {
        if (e instanceof KemiError) {
            if (e.status === 422) throw new ControlError("constraint", e.detail);
            if (e.status === 404) throw new ControlError("state", e.detail);
            throw new ControlError("busy", e.message);
        }
        throw new ControlError("busy", `Kemi unreachable: ${(e as Error)?.message ?? e}`);
    }

    // --- keeping a request alive

    // Called on every poll of a device. Returns the desired state after the
    // check (null: Matter asks for nothing now).
    async reconcile(deviceId: string, a: EvseAttributes, nowMs: number): Promise<Desired | null> {
        const rec = this.state.device(deviceId);
        const d = rec.desired;
        if (!d) return null;
        if (a.blocked) return d; // Kemi applies no limits to a blocked device
        const fresh = nowMs - (this.lastCommandMs.get(deviceId) ?? 0) < this.opt.graceMs;

        // someone else set or cleared the limit through /v1: last writer wins
        if (!fresh) {
            const ours = d.limitA === null ? a.commandId === null : a.commandId === d.commandId;
            if (!ours) {
                this.log.info(`${deviceId}: limit changed outside Matter (command ${a.commandId ?? "none"}); Matter request dropped`);
                rec.desired = null;
                this.state.save();
                return null;
            }
        }

        // chargingEnabledUntil reached: charging is to stop
        if (d.untilUnixS !== null && d.untilUnixS * 1000 <= nowMs) {
            try {
                return await this.disable(deviceId, nowMs);
            } catch (e) {
                if (!(e instanceof ControlError) || e.kind !== "state") throw e;
                // no pause in this Kemi: the nearest is its minimum, without an end
                if (!this.fallbackWarned.has(deviceId)) {
                    this.log.warn(`${deviceId}: chargingEnabledUntil reached but Kemi cannot pause; holding ${KEMI_MIN_A} A instead`);
                    this.fallbackWarned.add(deviceId);
                }
                const m: Desired = { limitA: KEMI_MIN_A, untilUnixS: null, commandId: null, expiresMs: null };
                await this.apply(deviceId, m, nowMs);
                this.lastCommandMs.set(deviceId, nowMs);
                rec.desired = m;
                this.state.save();
                return m;
            }
        }

        // renew before Kemi's limit runs out
        if (d.limitA !== null && d.expiresMs !== null && d.expiresMs - nowMs < this.opt.renewBeforeS * 1000) {
            await this.apply(deviceId, d, nowMs);
            this.lastCommandMs.set(deviceId, nowMs);
            this.state.save();
        }
        return d;
    }
}
