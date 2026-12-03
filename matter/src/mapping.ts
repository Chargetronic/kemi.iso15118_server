// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Pure mapping from the Kemi /v1 device view to the Matter EVSE attributes.
// No I/O here, so the rules can be tested without a Matter stack.

// epoch-s values: matter.js takes and gives Unix seconds and converts to the
// Matter epoch (2000-01-01) on the wire.

// The device view as GET /v1/devices/{id} returns it: only the fields read here.
export interface DeviceView {
    device_id: string;
    online: boolean | null;
    blocked: boolean | null;
    station_max_a: number;
    live?: {
        cp?: string | null;
        charging?: boolean | null;
        plugged_since?: string | null;
        power_w?: number | null;
        soc?: number | null;
        limit_a?: number | null;
        limit_until?: string | null;
        limit_source?: string | null;
        command_id?: number | null;
        limit_confirmed_at?: string | null;
        v2g_session_id?: string | null;
        control_mode?: string | null;
    } | null;
    metering?: { at?: string | null; p_w?: number | null; i_a?: number[] | null } | null;
    charge?: { energy_wh?: number | null; plugged_at?: string | null } | null;
    session?: {
        started_at?: string | null;
        ev?: { departure_time_s?: number | null; e_amount_wh?: number | null } | null;
    } | null;
    last_soc?: { soc: number; at?: string | null } | null;
    power_estimate?: { phases?: number; nominal_voltage_v?: number } | null;
}

// Values of EnergyEvse.State, SupplyState and FaultState (Matter 1.3+ § 9.3).
export const State = {
    NotPluggedIn: 0,
    PluggedInNoDemand: 1,
    PluggedInDemand: 2,
    PluggedInCharging: 3,
    Fault: 6,
} as const;

export const SupplyState = { Disabled: 0, ChargingEnabled: 1, DisabledError: 3 } as const;

export const FaultState = { NoError: 0, PilotShortCircuit: 10, Other: 255 } as const;

// The lowest current Kemi delivers while charging in every mode: the IEC 61851-1
// PWM floor. Kemi takes any limit from 0 (a pause: PWM off in basic mode, a
// 0 W limit in ISO 15118-2); above 0 it raises a limit to 6 A in basic mode and
// to the EV's own minimum in a digital session (Imatra ADR-006). Reported as
// MinimumChargeCurrent; the fallback in control.ts serves an older Kemi that
// answers 422 to 0 A.
export const KEMI_MIN_A = 6;

export interface EvseAttributes {
    reachable: boolean;
    blocked: boolean;
    state: number | null;
    supplyState: number;
    faultState: number;
    circuitCapacityMa: number;
    maximumChargeCurrentMa: number;
    minimumChargeCurrentMa: number;
    // the identity of the plug-in Kemi reports; a change means a new Matter session
    sessionKey: string | null;
    sessionDurationS: number | null;
    sessionEnergyMwh: number | null;
    stateOfCharge: number | null;
    // what the EV reported (ISO 15118-2 DepartureTime, EAmount), not user targets
    nextChargeTargetUnixS: number | null;
    nextChargeRequiredEnergyMwh: number | null;
    activePowerMw: number | null;
    absMaxPowerMw: number;
    // the limit in force and whose it is, for the bridge's own bookkeeping
    limitA: number | null;
    limitUntilMs: number | null;
    limitSource: string | null;
    commandId: number | null;
    // the device confirmed the limit of commandId (limit.applied); a pause held
    // as 6 A by a device that does not know the pause is never confirmed
    limitConfirmed: boolean;
}

function ms(iso: string | null | undefined): number | null {
    if (!iso) return null;
    const t = Date.parse(iso);
    return Number.isFinite(t) ? t : null;
}

export function evseAttributes(v: DeviceView, nowMs: number): EvseAttributes {
    const live = v.live ?? {};
    const online = v.online === true;
    const stationA = v.station_max_a;
    const phases = v.power_estimate?.phases ?? 1;
    const voltage = v.power_estimate?.nominal_voltage_v ?? 230;

    const cp = (live.cp ?? "").toUpperCase();
    let state: number | null;
    // a device blocked in Kemi still charges, on the station's PWM without Kemi
    let supplyState: number = SupplyState.ChargingEnabled;
    let faultState: number = FaultState.NoError;
    if (!online) {
        state = null; // cannot be determined
    } else if (cp === "E" || cp === "F") {
        state = State.Fault;
        supplyState = SupplyState.DisabledError;
        faultState = cp === "E" ? FaultState.PilotShortCircuit : FaultState.Other;
    } else if (cp === "C" || cp === "D") {
        state = live.charging ? State.PluggedInCharging : State.PluggedInDemand;
    } else if (cp === "B") {
        state = State.PluggedInNoDemand;
    } else {
        state = State.NotPluggedIn;
    }

    const untilMs = ms(live.limit_until);
    const limitActive = !v.blocked && live.limit_a != null && (untilMs == null || untilMs > nowMs);
    const limitA = limitActive ? (live.limit_a as number) : null;
    const maxA = limitA != null ? Math.min(limitA, stationA) : stationA;

    const plugged = state !== null && state !== State.NotPluggedIn;
    const pluggedMs = ms(live.plugged_since) ?? ms(v.charge?.plugged_at);
    const sessionKey = plugged ? (live.v2g_session_id ?? live.plugged_since ?? null) : null;

    // metering first (the clamps), the live power as a fallback
    let powerW: number | null = null;
    if (v.metering?.p_w != null) powerW = v.metering.p_w;
    else if (live.power_w != null) powerW = live.power_w;
    if (!online) powerW = null;
    else if (!plugged) powerW = 0; // a last reading from before the unplug is not current

    const soc = live.soc ?? v.last_soc?.soc ?? null;

    // DepartureTime counts from the EV's ChargeParameterDiscoveryReq; the
    // session start is the nearest time Kemi keeps
    const ev = v.session?.ev ?? null;
    const sessionStartMs = ms(v.session?.started_at);
    const departureS = ev?.departure_time_s ?? null;
    const targetUnixS = plugged && departureS != null && sessionStartMs != null
        ? Math.floor(sessionStartMs / 1000) + departureS : null;
    const eAmountWh = ev?.e_amount_wh ?? null;

    return {
        reachable: online,
        blocked: v.blocked === true,
        state,
        supplyState,
        faultState,
        circuitCapacityMa: Math.round(stationA * 1000),
        maximumChargeCurrentMa: Math.round(maxA * 1000),
        minimumChargeCurrentMa: KEMI_MIN_A * 1000,
        sessionKey,
        sessionDurationS: plugged && pluggedMs != null ? Math.max(0, Math.floor((nowMs - pluggedMs) / 1000)) : null,
        sessionEnergyMwh: plugged && v.charge?.energy_wh != null ? Math.round(v.charge.energy_wh * 1000) : null,
        stateOfCharge: plugged && soc != null ? Math.max(0, Math.min(100, Math.round(soc))) : null,
        nextChargeTargetUnixS: targetUnixS,
        nextChargeRequiredEnergyMwh: plugged && eAmountWh != null ? Math.round(eAmountWh * 1000) : null,
        activePowerMw: powerW != null ? Math.round(powerW * 1000) : null,
        absMaxPowerMw: Math.round(stationA * voltage * phases * 1000),
        limitA,
        limitUntilMs: limitActive ? untilMs : null,
        limitSource: limitActive ? (live.limit_source ?? null) : null,
        commandId: limitActive ? (live.command_id ?? null) : null,
        limitConfirmed: limitActive && live.limit_confirmed_at != null,
    };
}

// What EnableCharging asks Kemi for. maximumChargeCurrent is per phase (mA), as
// Kemi's limit_a is per phase (A).
export type LimitAction =
    | { kind: "clear" }
    | { kind: "limit"; limitA: number };

export function enableChargingAction(maximumChargeCurrentMa: number, stationMaxA: number): LimitAction {
    const a = maximumChargeCurrentMa / 1000;
    if (a >= stationMaxA) return { kind: "clear" };
    // Kemi takes 0.1 A steps (the ISO 15118-2 PhysicalValue the engine encodes)
    return { kind: "limit", limitA: Math.floor(a * 10) / 10 };
}
