// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

// Client of the Kemi local API (/v1). The bridge has no other way into Kemi:
// it reads and commands exactly as a HEMS would, with its own API key.

import type { DeviceView } from "./mapping.js";

export class KemiError extends Error {
    constructor(
        readonly status: number,
        readonly detail: string,
    ) {
        super(`Kemi API ${status}: ${detail}`);
    }
}

export interface DeviceListItem {
    device_id: string;
    online: boolean | null;
    command_id: number | null;
    limit_source: string | null;
}

export interface LimitResult {
    command_id: number;
    limit_a: number;
    expires_at: string;
}

export class KemiApi {
    constructor(
        readonly baseUrl: string,
        private readonly key: string,
        private readonly timeoutMs = 5000,
    ) {}

    private async call<T>(method: string, path: string, body?: unknown): Promise<T> {
        const res = await fetch(new URL(path, this.baseUrl), {
            method,
            headers: {
                "X-API-Key": this.key,
                ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
            },
            body: body !== undefined ? JSON.stringify(body) : undefined,
            signal: AbortSignal.timeout(this.timeoutMs),
        });
        const text = await res.text();
        let json: any = undefined;
        try {
            json = text ? JSON.parse(text) : undefined;
        } catch {
            // not JSON; keep the text for the error
        }
        if (!res.ok) {
            const detail = typeof json?.detail === "string" ? json.detail : text || res.statusText;
            throw new KemiError(res.status, detail);
        }
        return json as T;
    }

    async devices(): Promise<DeviceListItem[]> {
        const out: DeviceListItem[] = [];
        let cursor: string | null = null;
        do {
            const q: string = cursor ? `?cursor=${encodeURIComponent(cursor)}` : "";
            const page: { devices: DeviceListItem[]; next_cursor: string | null } = await this.call(
                "GET",
                `/v1/devices${q}`,
            );
            out.push(...page.devices);
            cursor = page.next_cursor;
        } while (cursor);
        return out;
    }

    device(id: string): Promise<DeviceView> {
        return this.call("GET", `/v1/devices/${encodeURIComponent(id)}`);
    }

    setLimit(id: string, limitA: number, durationS: number): Promise<LimitResult> {
        return this.call("POST", `/v1/devices/${encodeURIComponent(id)}/limit`, {
            limit_a: limitA,
            duration_s: durationS,
        });
    }

    async clearLimit(id: string): Promise<void> {
        await this.call("DELETE", `/v1/devices/${encodeURIComponent(id)}/limit`);
    }
}
