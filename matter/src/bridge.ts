// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Keeps one Matter EVSE endpoint per Kemi device in step with /v1, and turns
// Matter commands into /v1 calls through Control.

import { Endpoint } from "@matter/main";
import { ElectricalEnergyMeasurementServer } from "@matter/main/behaviors";
import { DeviceEnergyManagement, EnergyEvse } from "@matter/main/clusters";
import { AggregatorEndpoint } from "@matter/main/endpoints";
import { Control, ControlError, EnableRequest, Logger } from "./control.js";
import { EvseUpdate, evseHooks, evseOptions, KemiEvseEndpoint, KemiEvseServer, Transition } from "./evse.js";
import { KemiApi } from "./kemi.js";
import { DeviceView, evseAttributes, EvseAttributes } from "./mapping.js";
import { BridgeState } from "./state.js";

export interface BridgeOptions {
    pollMs: number; // per device view
    listMs: number; // device list (new devices)
}

type Evse = Endpoint<typeof KemiEvseEndpoint>;

// epoch-s 0 on the wire (2000-01-01): "charging disabled" (§ 9.3.8.4)
const MATTER_EPOCH_UNIX_S = 946_684_800;

const disabledUpdate: EvseUpdate = {
    chargingEnabledUntil: MATTER_EPOCH_UNIX_S,
    supplyState: EnergyEvse.SupplyState.Disabled,
    maximumChargeCurrent: 0,
};

// Endpoint ids are stable per device (matter.js keeps the endpoint number by id).
export function endpointIdOf(deviceId: string): string {
    return "dev-" + deviceId.replace(/[^A-Za-z0-9_-]/g, c => "_" + c.charCodeAt(0).toString(16));
}

export class Bridge {
    private endpoints = new Map<string, Evse>(); // device id -> endpoint
    private byEndpoint = new Map<string, string>(); // endpoint id -> device id
    private station = new Map<string, number>(); // device id -> station max, A
    private timers: NodeJS.Timeout[] = [];
    private polling = new Set<string>();
    private last = new Map<string, Transition>(); // what the events were last based on
    private lastEnergy = new Map<string, number>();
    private stopped = false;

    constructor(
        private readonly aggregator: Endpoint<AggregatorEndpoint>,
        private readonly kemi: KemiApi,
        private readonly control: Control,
        private readonly state: BridgeState,
        private readonly log: Logger,
        private readonly opt: BridgeOptions,
    ) {
        evseHooks.handler = {
            enableCharging: (ep, fabric, req) => this.onEnable(ep, fabric, req),
            disable: (ep, fabric) => this.onDisable(ep, fabric),
            mayCommand: fabric => fabric === undefined || this.control.isControl(fabric),
        };
    }

    async start() {
        await this.syncList();
        this.timers.push(setInterval(() => void this.syncList().catch(e => this.log.warn(`device list: ${e.message}`)), this.opt.listMs));
        this.timers.push(setInterval(() => void this.pollAll(), this.opt.pollMs));
    }

    stop() {
        this.stopped = true;
        for (const t of this.timers) clearInterval(t);
    }

    deviceOf(endpointId: string): string {
        const d = this.byEndpoint.get(endpointId);
        if (!d) throw new ControlError("state", "unknown endpoint");
        return d;
    }

    // --- Matter commands

    // The command handlers return the new attribute values; the EVSE behaviour
    // sets them in its own transaction (a set on the endpoint from here would
    // wait for the command's transaction).
    private async onEnable(endpointId: string, fabric: number | undefined, req: EnableRequest): Promise<EvseUpdate> {
        this.control.assertControl(fabric);
        const id = this.deviceOf(endpointId);
        const stationA = this.station.get(id);
        if (stationA === undefined) throw new ControlError("busy", "device not read from Kemi yet");
        const d = await this.control.enableCharging(id, stationA, req, Date.now());
        this.log.info(`${id}: EnableCharging max ${req.maximumChargeCurrent} mA` +
            (d.untilUnixS ? ` until ${new Date(d.untilUnixS * 1000).toISOString()}` : ""));
        if (d.limitA === 0) return disabledUpdate;
        return {
            chargingEnabledUntil: d.untilUnixS,
            supplyState: EnergyEvse.SupplyState.ChargingEnabled,
            maximumChargeCurrent: Math.round((d.limitA === null ? stationA : Math.min(d.limitA, stationA)) * 1000),
        };
    }

    private async onDisable(endpointId: string, fabric: number | undefined): Promise<EvseUpdate> {
        this.control.assertControl(fabric);
        const id = this.deviceOf(endpointId);
        await this.control.disable(id, Date.now());
        this.log.info(`${id}: Disable`);
        return disabledUpdate;
    }

    // --- following Kemi

    async syncList() {
        const list = await this.kemi.devices();
        for (const item of list) {
            if (this.endpoints.has(item.device_id)) continue;
            try {
                await this.add(await this.kemi.device(item.device_id));
            } catch (e: any) {
                this.log.warn(`${item.device_id}: not added: ${e.message}`);
            }
        }
    }

    private async add(v: DeviceView) {
        const now = Date.now();
        const a = evseAttributes(v, now);
        const id = endpointIdOf(v.device_id);
        const ep = new Endpoint(KemiEvseEndpoint, evseOptions({
            id,
            deviceId: v.device_id,
            stationMaxA: v.station_max_a,
            absMaxPowerMw: a.absMaxPowerMw,
        }));
        await this.aggregator.add(ep);
        this.endpoints.set(v.device_id, ep);
        this.byEndpoint.set(id, v.device_id);
        this.log.info(`${v.device_id}: EVSE endpoint ${ep.number}`);
        await this.apply(v.device_id, v, a);
    }

    private async pollAll() {
        if (this.stopped) return;
        for (const id of this.endpoints.keys()) {
            if (this.polling.has(id)) continue; // the previous poll still runs
            this.polling.add(id);
            this.pollOne(id)
                .catch(e => this.log.warn(`${id}: poll: ${e.message}`))
                .finally(() => this.polling.delete(id));
        }
    }

    async pollOne(id: string) {
        let v: DeviceView;
        try {
            v = await this.kemi.device(id);
        } catch (e) {
            await this.endpoints.get(id)?.set({ bridgedDeviceBasicInformation: { reachable: false } });
            throw e;
        }
        const now = Date.now();
        const a = evseAttributes(v, now);
        await this.control.reconcile(id, a, now).catch(e => this.log.warn(`${id}: renew: ${e.message}`));
        await this.apply(id, v, a);
    }

    private async apply(id: string, v: DeviceView, a: EvseAttributes) {
        const ep = this.endpoints.get(id);
        if (!ep) return;
        this.station.set(id, v.station_max_a);
        const rec = this.state.device(id);
        const wasKey = rec.sessionKey;
        const newSession = this.state.trackSession(id, a.sessionKey, a.sessionEnergyMwh);
        if (newSession || wasKey !== rec.sessionKey) this.state.save();

        const d = rec.desired;
        // a Matter Disable shows once the device confirmed the 0 A pause
        // (limit.applied); accepted by Kemi only, or held as 6 A by a device
        // that does not know the pause (pause.unsupported), it stays enabled
        const disabled = d !== null && d.limitA === 0 && a.limitA === 0 && a.limitConfirmed;
        await ep.set({
            bridgedDeviceBasicInformation: { reachable: a.reachable },
            energyEvse: {
                state: a.state,
                supplyState: disabled ? EnergyEvse.SupplyState.Disabled : a.supplyState,
                faultState: a.faultState,
                chargingEnabledUntil: disabled ? MATTER_EPOCH_UNIX_S : d?.untilUnixS ?? null,
                circuitCapacity: a.circuitCapacityMa,
                minimumChargeCurrent: a.minimumChargeCurrentMa,
                maximumChargeCurrent: a.maximumChargeCurrentMa,
                sessionId: a.sessionKey !== null || rec.sessionCounter > 0 ? rec.sessionCounter : null,
                sessionDuration: a.sessionDurationS,
                sessionEnergyCharged: a.sessionEnergyMwh,
                stateOfCharge: a.stateOfCharge,
                nextChargeTargetTime: a.nextChargeTargetUnixS === null ? null : a.nextChargeTargetUnixS,
                nextChargeRequiredEnergy: a.nextChargeRequiredEnergyMwh,
            },
            deviceEnergyManagement: {
                esaState: a.reachable ? DeviceEnergyManagement.EsaState.Online : DeviceEnergyManagement.EsaState.Offline,
                absMaxPower: a.absMaxPowerMw,
            },
            electricalPowerMeasurement: { activePower: a.activePowerMw },
        });
        const next: Transition = {
            state: a.state,
            faultState: a.faultState,
            sessionId: a.sessionKey !== null ? rec.sessionCounter : null,
            durationS: a.sessionDurationS,
            energyMwh: a.sessionEnergyMwh,
            maximumCurrentMa: a.maximumChargeCurrentMa,
            disabledByMatter: d !== null && d.limitA === 0,
        };
        const prev = this.last.get(id);
        // the first read after a start sets the baseline; states it cannot
        // determine (offline) raise no events either way
        if (prev && next.state !== null && (prev.state !== null || next.faultState !== prev.faultState)) {
            await ep.act(agent => agent.get(KemiEvseServer).transition(prev, next));
        }
        if (next.state !== null || !prev) this.last.set(id, next);

        const energy = this.state.cumulativeMwh(id);
        if (this.lastEnergy.get(id) !== energy) {
            this.lastEnergy.set(id, energy);
            await ep.act(agent =>
                agent.get(ElectricalEnergyMeasurementServer).setMeasurement({
                    cumulativeEnergy: { imported: { energy } },
                }),
            );
        }
    }
}
