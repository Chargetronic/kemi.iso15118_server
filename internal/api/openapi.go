// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package api

import "net/http"

const apiDesc = `Local API of Kemi, the ISO 15118 server of one home (installed on its HEMS).

The only interface between Kemi and the HEMS: the HEMS reads what each car needs and
sends its control (a limit per device in A or W, 0 = pause; charging profiles as in OCPP 2.0.1). Header X-API-Key; rights per key:
read, control, debug. Same contract as Imatra's /v1, without group activations.
Reading comes from tables filled from the event feed: every answer has X-Data-Lag-Ms,
every row its as_of. Lists page by cursor = previous next_cursor until it is null.
Commands are asynchronous (202 + command_id); the device confirms them and the feed
carries limit.applied. Event schema: GET /v1/events/schema.`

type op = map[string]any

func get(summary, right string) op {
	return op{"summary": summary, "x-right": right, "responses": op{"200": op{"description": "OK"}}}
}

func idParam(name string) []op {
	return []op{{"name": name, "in": "path", "required": true, "schema": op{"type": "string"}}}
}

func (s *Server) openapi(w http.ResponseWriter, _ *http.Request) {
	limitBody := op{"required": true, "content": op{"application/json": op{"schema": op{
		"type": "object", "required": []string{"duration_s"},
		"properties": op{"limit_a": op{"type": "number", "description": "per phase, A (0 = pause .. station limit); below the EV's minimum raised to it, in basic mode to 6 A. Give limit_a or limit_w"},
			"limit_w":    op{"type": "number", "description": "over the session's phases, W (converted with the phases of each session); 0 = pause"},
			"duration_s": op{"type": "integer", "description": "how long the limit holds, s (1 .. 86400)"}}}}}}
	dev := idParam("id")
	withParams := func(o op, p []op) op { o["parameters"] = p; return o }
	paths := op{
		"/v1/devices":            op{"get": get("Devices with live state and attributes, by id, 1000 a page", "read")},
		"/v1/devices/{id}":       op{"get": withParams(get("One device: live state, EV need, power, power estimate, limit in force, metering. Station ceiling (ADR-006): station_max_a is the static station limit (settings, the device's rated_a, the rules; a limit above it: 422); station_pwm_a the current the station offers by its own PWM in this plug-in; ceiling_a what holds the EV now, ceiling_source what set it (settings, rated_a, rated_current_a, install_max_current_a, station_pwm); phases as the device reported; limit.applied_a the current the device applied", "read"), dev)},
		"/v1/devices/{id}/limit": op{"post": withParams(op{"summary": "Set a current limit (asynchronous; confirmed by the device)", "x-right": "control", "requestBody": limitBody, "responses": op{"202": op{"description": "accepted"}}}, dev), "delete": withParams(op{"summary": "Cancel the limit in force", "x-right": "control", "responses": op{"202": op{"description": "accepted"}}}, dev)},
		"/v1/devices/{id}/charging-profiles": op{"put": withParams(get("Set a charging profile (OCPP SetChargingProfile): replaces the one with the same id, and the one with the same purpose and stack level", "control"), dev),
			"get":    withParams(get("The device's charging profiles (OCPP GetChargingProfiles); ?purpose=", "read"), dev),
			"delete": withParams(get("Clear charging profiles (OCPP ClearChargingProfile); ?id= ?purpose= ?stack_level=", "control"), dev)},
		"/v1/devices/{id}/composite-schedule": op{"get": withParams(get("The composite schedule of the next 24 h (OCPP GetCompositeSchedule)", "read"), dev)},
		"/v1/devices/{id}/block":              op{"put": withParams(get("Block the device locally", "control"), dev), "delete": withParams(get("Unblock the device", "control"), dev)},
		"/v1/devices/{id}/config":             op{"get": withParams(get("The device's settings in force, defaults, history", "read"), dev), "put": withParams(get("Save a new version of the device's settings", "control"), dev)},
		"/v1/config/fields":                   op{"get": get("The device settings: sections, fields, limits, defaults", "read")},
		"/v1/sessions":                        op{"get": get("Plug-in sessions (summaries), newest first, 1000 a page", "read")},
		"/v1/sessions/{id}":                   op{"get": withParams(get("One plug-in session", "read"), dev)},
		"/v1/events":                          op{"get": get("Event feed by cursor (seq)", "read")},
		"/v1/events/schema":                   op{"get": get("JSON Schema of the feed events", "read")},
		"/v1/debug/sessions/{id}/messages":    op{"get": withParams(get("Journal of a digital (V2G) session", "debug"), dev)},
		"/v1/system":                          op{"get": get("This Kemi: edition, health, registry from the service layer, settings", "read")},
	}
	writeJSON(w, 200, op{
		"openapi": "3.1.0",
		"info": op{"title": "Kemi — local API", "version": "1.0.0", "description": apiDesc,
			"license": op{"name": "Apache 2.0", "identifier": "Apache-2.0"}},
		"servers":    []op{{"url": "/", "description": "Kemi on the HEMS (local network)"}},
		"paths":      paths,
		"components": op{"securitySchemes": op{"apiKey": op{"type": "apiKey", "in": "header", "name": "X-API-Key"}}},
		"security":   []op{{"apiKey": []string{}}},
	})
}
