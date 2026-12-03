// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

import assert from "node:assert/strict";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, it } from "node:test";
import { Control, ControlError } from "../src/control.js";
import { KemiApi, KemiError, LimitResult } from "../src/kemi.js";
import { DeviceView, enableChargingAction, evseAttributes, State, SupplyState } from "../src/mapping.js";
import { BridgeState } from "../src/state.js";

const NOW = Date.parse("2026-11-28T12:00:00Z");

function view(p: Partial<DeviceView> & { live?: DeviceView["live"] } = {}): DeviceView {
    return {
        device_id: "d1",
        online: true,
        blocked: false,
        station_max_a: 16,
        power_estimate: { phases: 3, nominal_voltage_v: 230 },
        ...p,
    };
}

describe("evseAttributes", () => {
    it("maps CP states", () => {
        assert.equal(evseAttributes(view({ live: { cp: "A" } }), NOW).state, State.NotPluggedIn);
        assert.equal(evseAttributes(view({ live: { cp: "B" } }), NOW).state, State.PluggedInNoDemand);
        assert.equal(evseAttributes(view({ live: { cp: "C", charging: false } }), NOW).state, State.PluggedInDemand);
        assert.equal(evseAttributes(view({ live: { cp: "C", charging: true } }), NOW).state, State.PluggedInCharging);
        const e = evseAttributes(view({ live: { cp: "E" } }), NOW);
        assert.equal(e.state, State.Fault);
        assert.equal(e.supplyState, SupplyState.DisabledError);
        assert.notEqual(e.faultState, 0);
    });

    it("a limit counts as confirmed only after the device's limit.applied", () => {
        const until = new Date(NOW + 60_000).toISOString();
        const pending = evseAttributes(view({ live: { cp: "C", limit_a: 0, limit_until: until, command_id: 8 } }), NOW);
        assert.equal(pending.limitConfirmed, false);
        const done = evseAttributes(view({ live: { cp: "C", limit_a: 0, limit_until: until, command_id: 8,
            limit_confirmed_at: new Date(NOW - 500).toISOString() } }), NOW);
        assert.equal(done.limitConfirmed, true);
    });

    it("cannot determine the state of an offline device", () => {
        const a = evseAttributes(view({ online: false, live: { cp: "C", charging: true, power_w: 5000 } }), NOW);
        assert.equal(a.state, null);
        assert.equal(a.reachable, false);
        assert.equal(a.activePowerMw, null);
    });

    it("takes the lower of limit and station, in mA", () => {
        const until = new Date(NOW + 60_000).toISOString();
        const a = evseAttributes(view({ live: { cp: "C", limit_a: 10, limit_until: until, command_id: 7 } }), NOW);
        assert.equal(a.maximumChargeCurrentMa, 10000);
        assert.equal(a.circuitCapacityMa, 16000);
        assert.equal(a.commandId, 7);
        // an expired limit no longer counts
        const old = evseAttributes(view({ live: { cp: "C", limit_a: 10, limit_until: new Date(NOW - 1).toISOString(), command_id: 7 } }), NOW);
        assert.equal(old.maximumChargeCurrentMa, 16000);
        assert.equal(old.commandId, null);
        // the station default Kemi reports after a clear carries no command
        const st = evseAttributes(view({ live: { cp: "C", limit_a: 16, limit_source: "station", command_id: null } }), NOW);
        assert.equal(st.commandId, null);
        assert.equal(st.maximumChargeCurrentMa, 16000);
    });

    it("ignores limits of a blocked device (it charges on the station PWM)", () => {
        const a = evseAttributes(view({ blocked: true, live: { cp: "C", charging: true, limit_a: 8, command_id: 3 } }), NOW);
        assert.equal(a.supplyState, SupplyState.ChargingEnabled);
        assert.equal(a.maximumChargeCurrentMa, 16000);
        assert.equal(a.blocked, true);
    });

    it("reports session values only while plugged in", () => {
        const plugged = new Date(NOW - 600_000).toISOString();
        const v = view({
            live: { cp: "C", charging: true, plugged_since: plugged, v2g_session_id: "s1", soc: 41.6, power_w: 7360 },
            charge: { energy_wh: 1234.5 },
            metering: { p_w: 7000 },
            session: { started_at: plugged, ev: { departure_time_s: 3600, e_amount_wh: 20000 } },
        });
        const a = evseAttributes(v, NOW);
        assert.equal(a.sessionKey, "s1");
        assert.equal(a.sessionDurationS, 600);
        assert.equal(a.sessionEnergyMwh, 1234500);
        assert.equal(a.stateOfCharge, 42);
        assert.equal(a.activePowerMw, 7_000_000, "metering before the live estimate");
        assert.equal(a.nextChargeTargetUnixS, Math.floor((NOW - 600_000) / 1000) + 3600);
        assert.equal(a.nextChargeRequiredEnergyMwh, 20_000_000);
        assert.equal(a.absMaxPowerMw, 16 * 230 * 3 * 1000);

        const out = evseAttributes(view({ live: { cp: "A" }, charge: { energy_wh: 1234.5 }, metering: { p_w: 7000 } }), NOW);
        assert.equal(out.sessionKey, null);
        assert.equal(out.sessionEnergyMwh, null);
        assert.equal(out.activePowerMw, 0, "no stale power after the unplug");
    });
});

describe("enableChargingAction", () => {
    it("clears at or above the station maximum", () => {
        assert.deepEqual(enableChargingAction(16000, 16), { kind: "clear" });
        assert.deepEqual(enableChargingAction(80000, 16), { kind: "clear" });
    });
    it("rounds down to 0.1 A", () => {
        assert.deepEqual(enableChargingAction(10049, 16), { kind: "limit", limitA: 10 });
        assert.deepEqual(enableChargingAction(6150, 16), { kind: "limit", limitA: 6.1 });
    });
});

// A Kemi that takes limits from minA up: 0 like the current API (0 = pause),
// 6 like Kemi before the power model.
class FakeKemi {
    calls: string[] = [];
    next = 100;
    constructor(public minA = 0) {}
    async setLimit(id: string, limitA: number, durationS: number): Promise<LimitResult> {
        this.calls.push(`set ${id} ${limitA} ${durationS}`);
        if (limitA < this.minA) throw new KemiError(422, `limit_a below ${this.minA} A (IEC 61851-1)`);
        return { command_id: this.next++, limit_a: limitA, expires_at: new Date(NOW + durationS * 1000).toISOString() };
    }
    async clearLimit(id: string) {
        this.calls.push(`clear ${id}`);
    }
}

const nolog = { info() {}, warn() {} };

function setup(minA = 0) {
    const kemi = new FakeKemi(minA);
    const state = new BridgeState(join(mkdtempSync(join(tmpdir(), "km-")), "s.json"));
    const control = new Control(kemi as unknown as KemiApi, state, nolog, {
        holdS: 3600, renewBeforeS: 600, graceMs: 5000, policy: "first",
    });
    return { kemi, state, control };
}

const attrs = (p: Partial<ReturnType<typeof evseAttributes>>) => ({
    ...evseAttributes(view({ live: { cp: "C", charging: true } }), NOW),
    ...p,
});

describe("Control", () => {
    it("gives control to the first fabric only, and frees it on removal", () => {
        const { control, state } = setup();
        control.fabricAdded({ fabricIndex: 1, fabricId: "1", vendorId: 0xfff1 });
        control.fabricAdded({ fabricIndex: 2, fabricId: "2", vendorId: 0xfff2 });
        assert.equal(state.data.control?.fabricIndex, 1);
        assert.doesNotThrow(() => control.assertControl(1));
        assert.throws(() => control.assertControl(2), (e: ControlError) => e.kind === "access");
        assert.doesNotThrow(() => control.assertControl(undefined), "the bridge itself");
        control.fabricRemoved(2);
        assert.equal(state.data.control?.fabricIndex, 1);
        control.fabricRemoved(1);
        assert.equal(state.data.control, null);
        assert.throws(() => control.assertControl(1));
    });

    it("turns EnableCharging into a Kemi limit and keeps it", async () => {
        const { control, kemi, state } = setup();
        const d = await control.enableCharging("d1", 16, { chargingEnabledUntil: null, minimumChargeCurrent: 6000, maximumChargeCurrent: 10000 }, NOW);
        assert.deepEqual(kemi.calls, ["set d1 10 3600"]);
        assert.equal(d.commandId, 100);
        assert.equal(state.device("d1").desired?.limitA, 10);
        await control.enableCharging("d1", 16, { chargingEnabledUntil: null, minimumChargeCurrent: 6000, maximumChargeCurrent: 16000 }, NOW);
        assert.equal(kemi.calls.at(-1), "clear d1");
        assert.equal(state.device("d1").desired?.limitA, null);
    });

    it("rejects a bad range and passes Kemi's refusals on (an older Kemi without 0 A)", async () => {
        const { control } = setup(6);
        await assert.rejects(control.enableCharging("d1", 16, { chargingEnabledUntil: null, minimumChargeCurrent: 9000, maximumChargeCurrent: 8000 }, NOW),
            (e: ControlError) => e.kind === "constraint");
        await assert.rejects(control.enableCharging("d1", 16, { chargingEnabledUntil: null, minimumChargeCurrent: 0, maximumChargeCurrent: 4000 }, NOW),
            (e: ControlError) => e.kind === "constraint");
        await assert.rejects(control.disable("d1", NOW), (e: ControlError) => e.kind === "state");
    });

    it("Disable is a 0 A limit (a pause in Kemi)", async () => {
        const { control, kemi } = setup();
        const d = await control.disable("d1", NOW);
        assert.equal(d.limitA, 0);
        assert.deepEqual(kemi.calls, ["set d1 0 3600"]);
    });

    it("passes a maximum below 6 A on; Kemi raises it to the EV's minimum", async () => {
        const { control, kemi } = setup();
        const d = await control.enableCharging("d1", 16, { chargingEnabledUntil: null, minimumChargeCurrent: 0, maximumChargeCurrent: 4000 }, NOW);
        assert.equal(d.limitA, 4);
        assert.deepEqual(kemi.calls, ["set d1 4 3600"]);
    });

    it("a chargingEnabledUntil in the past is a Disable; a future one ends the limit then", async () => {
        const { control, kemi } = setup(0);
        await control.enableCharging("d1", 16, { chargingEnabledUntil: NOW / 1000 - 10, minimumChargeCurrent: 6000, maximumChargeCurrent: 10000 }, NOW);
        assert.deepEqual(kemi.calls, ["set d1 0 3600"]);
        await control.enableCharging("d1", 16, { chargingEnabledUntil: NOW / 1000 + 120, minimumChargeCurrent: 6000, maximumChargeCurrent: 10000 }, NOW);
        assert.equal(kemi.calls.at(-1), "set d1 10 120");
    });

    it("drops its request when someone else commands through /v1", async () => {
        const { control, state } = setup();
        await control.enableCharging("d1", 16, { chargingEnabledUntil: null, minimumChargeCurrent: 6000, maximumChargeCurrent: 10000 }, NOW);
        // within the grace Kemi may still show the old state
        assert.ok(await control.reconcile("d1", attrs({ commandId: 5 }), NOW + 1000));
        // ours: kept
        assert.ok(await control.reconcile("d1", attrs({ commandId: 100 }), NOW + 10_000));
        // another command: dropped
        assert.equal(await control.reconcile("d1", attrs({ commandId: 101 }), NOW + 11_000), null);
        assert.equal(state.device("d1").desired, null);
    });

    it("renews before Kemi's limit runs out", async () => {
        const { control, kemi } = setup();
        await control.enableCharging("d1", 16, { chargingEnabledUntil: null, minimumChargeCurrent: 6000, maximumChargeCurrent: 10000 }, NOW);
        await control.reconcile("d1", attrs({ commandId: 100 }), NOW + 60_000);
        assert.equal(kemi.calls.length, 1);
        const d = await control.reconcile("d1", attrs({ commandId: 100 }), NOW + 3_100_000);
        assert.equal(kemi.calls.length, 2);
        assert.equal(d?.commandId, 101);
    });

    it("at chargingEnabledUntil without a pause in Kemi: holds the minimum", async () => {
        const { control, kemi, state } = setup(6);
        await control.enableCharging("d1", 16, { chargingEnabledUntil: NOW / 1000 + 60, minimumChargeCurrent: 6000, maximumChargeCurrent: 10000 }, NOW);
        const d = await control.reconcile("d1", attrs({ commandId: 100 }), NOW + 61_000);
        assert.deepEqual(kemi.calls.slice(1), ["set d1 0 3600", "set d1 6 3600"]);
        assert.equal(d?.limitA, 6);
        assert.equal(state.device("d1").desired?.untilUnixS, null);
    });
});

describe("BridgeState", () => {
    it("counts sessions and keeps cumulative energy", () => {
        const s = new BridgeState(join(mkdtempSync(join(tmpdir(), "km-")), "s.json"));
        assert.equal(s.trackSession("d1", "a", 1000), true);
        assert.equal(s.trackSession("d1", "a", 5000), false);
        assert.equal(s.cumulativeMwh("d1"), 5000);
        s.trackSession("d1", null, null); // unplugged
        assert.equal(s.cumulativeMwh("d1"), 5000);
        assert.equal(s.trackSession("d1", "b", 200), true);
        assert.equal(s.device("d1").sessionCounter, 2);
        assert.equal(s.cumulativeMwh("d1"), 5200);
        s.save();
        const r = new BridgeState((s as any).path).load();
        assert.equal(r.device("d1").sessionCounter, 2);
    });
});
