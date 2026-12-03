-- SPDX-License-Identifier: Apache-2.0
-- Copyright Contributors to the project. See NOTICE.

-- Phases fallback (Imatra ADR-006, schema 005 there; 29.11.2026).
--
-- devices.phases_both: the plug-in now is offered one and three phases,
-- whatever the profile (number_phases) or the rule phases_auto says. Set by
-- the engine when an EV left a session in which it was offered one phase
-- only (it ended after ServiceDiscovery, or asked for three phases and was
-- refused: event phases.rejected); cleared with the plug-in (plugged /
-- unplugged).

ALTER TABLE devices ADD COLUMN phases_both INTEGER NOT NULL DEFAULT 0;
