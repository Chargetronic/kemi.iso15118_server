// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// The Matter endpoint of one charger: an EVSE (Matter 1.3+, § 14.1) composed
// with Device Energy Management and Electrical Sensor on the same endpoint,
// bridged under the aggregator.

import {
    BridgedDeviceBasicInformationServer,
    DeviceEnergyManagementServer,
    ElectricalEnergyMeasurementServer,
    ElectricalPowerMeasurementServer,
    EnergyEvseModeServer,
    EnergyEvseServer,
    PowerSourceServer,
    PowerTopologyServer,
} from "@matter/main/behaviors";
import {
    DeviceEnergyManagement,
    ElectricalEnergyMeasurement,
    ElectricalPowerMeasurement,
    EnergyEvse,
    EnergyEvseMode,
    PowerSource,
    PowerTopology,
} from "@matter/main/clusters";
import { EnergyEvseDevice } from "@matter/main/devices";
import {
    BridgedNodeEndpoint,
    DeviceEnergyManagementEndpoint,
    ElectricalSensorEndpoint,
    PowerSourceEndpoint,
} from "@matter/main/endpoints";
import { ModeBase } from "@matter/main/clusters/mode-base";
import { MeasurementType, Status, StatusResponseError } from "@matter/main/types";
import { ControlError, EnableRequest } from "./control.js";

// What the EVSE behaviour calls back into; set by the bridge before start.
export interface EvseUpdate {
    chargingEnabledUntil: number | null;
    supplyState: EnergyEvse.SupplyState;
    maximumChargeCurrent: number;
}

export interface EvseHandler {
    enableCharging(endpointId: string, fabricIndex: number | undefined, req: EnableRequest): Promise<EvseUpdate>;
    disable(endpointId: string, fabricIndex: number | undefined): Promise<EvseUpdate>;
    mayCommand(fabricIndex: number | undefined): boolean;
}

export const evseHooks: { handler?: EvseHandler } = {};

function statusOf(e: unknown): StatusResponseError {
    if (e instanceof ControlError) {
        const code = {
            access: Status.UnsupportedAccess,
            constraint: Status.ConstraintError,
            state: Status.InvalidInState,
            busy: Status.Busy,
        }[e.kind];
        return new StatusResponseError(e.message, code);
    }
    return new StatusResponseError(String((e as Error)?.message ?? e), Status.Failure);
}

export class KemiEvseServer extends EnergyEvseServer.with(
    EnergyEvse.Feature.ChargingPreferences, // mandatory since Matter 1.4
    EnergyEvse.Feature.SoCReporting,
) {
    override async enableCharging(req: EnergyEvse.EnableChargingRequest) {
        const h = evseHooks.handler;
        if (!h) throw new StatusResponseError("bridge not ready", Status.Busy);
        let u: EvseUpdate;
        try {
            u = await h.enableCharging(this.endpoint.id, this.context.fabric, {
                chargingEnabledUntil: req.chargingEnabledUntil,
                minimumChargeCurrent: Number(req.minimumChargeCurrent),
                maximumChargeCurrent: Number(req.maximumChargeCurrent),
            });
        } catch (e) {
            throw statusOf(e);
        }
        this.update(u);
    }

    override async disable() {
        const h = evseHooks.handler;
        if (!h) throw new StatusResponseError("bridge not ready", Status.Busy);
        let u: EvseUpdate;
        try {
            u = await h.disable(this.endpoint.id, this.context.fabric);
        } catch (e) {
            throw statusOf(e);
        }
        this.update(u);
    }

    // The mandatory EVSE events (§ 9.3.10), from the state change the bridge saw.
    transition(prev: Transition, next: Transition) {
        const ev = this.events;
        const ctx = this.context;
        const sid = next.sessionId ?? prev.sessionId ?? 0;
        const plugged = (s: number | null) => s !== null && s !== EnergyEvse.State.NotPluggedIn;
        const charging = (s: number | null) => s === EnergyEvse.State.PluggedInCharging;
        if (charging(prev.state) && !charging(next.state)) {
            ev.energyTransferStopped.emit({
                sessionId: prev.sessionId ?? sid,
                state: (next.state ?? EnergyEvse.State.NotPluggedIn) as EnergyEvse.State,
                reason: next.disabledByMatter ? EnergyEvse.EnergyTransferStoppedReason.EvseStopped
                    : EnergyEvse.EnergyTransferStoppedReason.EvStopped,
                energyTransferred: next.energyMwh ?? prev.energyMwh ?? 0,
            }, ctx);
        }
        if (plugged(prev.state) && !plugged(next.state) && next.state !== null) {
            ev.evNotDetected.emit({
                sessionId: prev.sessionId ?? sid,
                state: (prev.state ?? EnergyEvse.State.NotPluggedIn) as EnergyEvse.State,
                sessionDuration: prev.durationS ?? 0,
                sessionEnergyCharged: prev.energyMwh ?? 0,
            }, ctx);
        }
        if (!plugged(prev.state) && plugged(next.state)) {
            ev.evConnected.emit({ sessionId: sid }, ctx);
        }
        if (!charging(prev.state) && charging(next.state)) {
            ev.energyTransferStarted.emit({
                sessionId: sid,
                state: EnergyEvse.State.PluggedInCharging,
                maximumCurrent: next.maximumCurrentMa,
            }, ctx);
        }
        if (prev.faultState !== next.faultState) {
            ev.fault.emit({
                sessionId: next.sessionId,
                state: (next.state ?? EnergyEvse.State.Fault) as EnergyEvse.State,
                faultStatePreviousState: prev.faultState as EnergyEvse.FaultState,
                faultStateCurrentState: next.faultState as EnergyEvse.FaultState,
            }, ctx);
        }
    }

    private update(u: EvseUpdate) {
        this.state.chargingEnabledUntil = u.chargingEnabledUntil;
        this.state.supplyState = u.supplyState;
        this.state.maximumChargeCurrent = u.maximumChargeCurrent;
    }

    // Charging targets: the HEMS schedules, Kemi does not. Targets are refused
    // rather than stored and ignored; the NextCharge* attributes carry what the
    // EV reported (departure time, energy need).
    override setTargets() {
        throw new StatusResponseError("Kemi keeps no charging targets: the HEMS schedules and sets the limit", Status.Failure);
    }

    override getTargets() {
        return { chargingTargetSchedules: [] };
    }

    override clearTargets() {}

    override startDiagnostics() {
        // § 9.3.9.4: only from Disabled; Kemi has no diagnostics mode
        throw new StatusResponseError("no diagnostics mode", Status.Failure);
    }
}

// Mode changes only from the control fabric, like the EVSE commands.
export class KemiEvseModeServer extends EnergyEvseModeServer {
    override changeToMode(req: ModeBase.ChangeToModeRequest) {
        const h = evseHooks.handler;
        if (!h?.mayCommand(this.context.fabric)) {
            throw new StatusResponseError("only the control fabric (the HEMS) may change the mode", Status.UnsupportedAccess);
        }
        return super.changeToMode(req);
    }
}

export interface Transition {
    state: number | null;
    faultState: number;
    sessionId: number | null;
    durationS: number | null;
    energyMwh: number | null;
    maximumCurrentMa: number;
    disabledByMatter: boolean;
}

export const KemiEvseEndpoint = EnergyEvseDevice.with(
    BridgedDeviceBasicInformationServer,
    KemiEvseServer,
    KemiEvseModeServer,
    // the cluster needs one of its features; Kemi has no forecast to give (null)
    DeviceEnergyManagementServer.with(DeviceEnergyManagement.Feature.PowerForecastReporting),
    ElectricalPowerMeasurementServer.with(ElectricalPowerMeasurement.Feature.AlternatingCurrent),
    ElectricalEnergyMeasurementServer.with(
        ElectricalEnergyMeasurement.Feature.ImportedEnergy,
        ElectricalEnergyMeasurement.Feature.CumulativeEnergy,
    ),
    PowerTopologyServer.with(PowerTopology.Feature.NodeTopology),
    PowerSourceServer.with(PowerSource.Feature.Wired),
);

const accuracy = (measurementType: MeasurementType) => ({
    measurementType,
    measured: true,
    minMeasuredValue: 0,
    maxMeasuredValue: Number.MAX_SAFE_INTEGER,
    // not a calibrated figure: current from the device's clamps, power at the
    // nominal voltage (no voltage measurement); 5 % stated as a rough bound
    accuracyRanges: [{ rangeMin: 0, rangeMax: Number.MAX_SAFE_INTEGER, percentMax: 500 }],
});

export interface EvseInit {
    id: string;
    deviceId: string;
    stationMaxA: number;
    absMaxPowerMw: number;
}

// Initial state of an endpoint; the bridge fills in the live values.
export function evseOptions(i: EvseInit) {
    const deviceTypeList = [
        { deviceType: EnergyEvseDevice.deviceType, revision: EnergyEvseDevice.deviceRevision },
        { deviceType: DeviceEnergyManagementEndpoint.deviceType, revision: DeviceEnergyManagementEndpoint.deviceRevision },
        { deviceType: ElectricalSensorEndpoint.deviceType, revision: ElectricalSensorEndpoint.deviceRevision },
        { deviceType: PowerSourceEndpoint.deviceType, revision: PowerSourceEndpoint.deviceRevision },
        { deviceType: BridgedNodeEndpoint.deviceType, revision: BridgedNodeEndpoint.deviceRevision },
    ];
    const label = i.deviceId.slice(0, 32);
    return {
        id: i.id,
        descriptor: { deviceTypeList },
        bridgedDeviceBasicInformation: {
            vendorName: "Chargetronic",
            productName: "SmartPlug",
            nodeLabel: label,
            serialNumber: i.deviceId.slice(0, 32),
            uniqueId: ("kemi:" + i.deviceId).slice(0, 32),
            reachable: false,
        },
        energyEvse: {
            state: null,
            supplyState: EnergyEvse.SupplyState.ChargingEnabled,
            faultState: EnergyEvse.FaultState.NoError,
            chargingEnabledUntil: null,
            circuitCapacity: Math.round(i.stationMaxA * 1000),
            minimumChargeCurrent: 6000,
            maximumChargeCurrent: Math.round(i.stationMaxA * 1000),
            sessionId: null,
            sessionDuration: null,
            sessionEnergyCharged: null,
            nextChargeStartTime: null,
            nextChargeTargetTime: null,
            nextChargeRequiredEnergy: null,
            nextChargeTargetSoC: null,
            stateOfCharge: null,
            batteryCapacity: null,
        },
        energyEvseMode: {
            // Kemi has no modes of its own: the mode records what the HEMS says it does
            supportedModes: [
                { label: "Manual", mode: 0, modeTags: [{ value: EnergyEvseMode.ModeTag.Manual }] },
                { label: "Managed by the HEMS", mode: 1, modeTags: [{ value: EnergyEvseMode.ModeTag.Auto }] },
            ],
            currentMode: 0,
        },
        deviceEnergyManagement: {
            esaType: DeviceEnergyManagement.EsaType.Evse,
            esaCanGenerate: false,
            esaState: DeviceEnergyManagement.EsaState.Offline,
            absMinPower: 0,
            absMaxPower: i.absMaxPowerMw,
            forecast: null,
        },
        electricalPowerMeasurement: {
            powerMode: ElectricalPowerMeasurement.PowerMode.Ac,
            numberOfMeasurementTypes: 1,
            accuracy: [accuracy(MeasurementType.ActivePower)],
            activePower: null,
        },
        powerSource: {
            status: PowerSource.PowerSourceStatus.Active,
            order: 0,
            description: "Mains (the station)",
            wiredCurrentType: PowerSource.WiredCurrentType.Ac,
        },
        electricalEnergyMeasurement: {
            accuracy: accuracy(MeasurementType.ElectricalEnergy),
        },
    };
}
