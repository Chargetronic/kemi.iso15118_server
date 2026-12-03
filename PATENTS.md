# Patents

## The software licence

Kemi is licensed under the Apache License, Version 2.0 ([LICENSE](LICENSE)).
Section 3 of that licence gives every user a patent licence from each
contributor for the patent claims that the contributor's contribution infringes
by itself or in combination with Kemi. This notice does not change, limit or
add to the Apache License 2.0.

## Patents of Salute Solutions Oy

Salute Solutions Oy (Chargetronic) holds patent applications on smart charging
of electric vehicles with cloud computing: Finnish application FI 20246111 A1
and European application EP 4711188 A1, and any patents granted on them. Their
claims describe a system of a server, a charging station or charging device
and an electric vehicle, and methods carried out in it.

## What the Apache licence covers

- Using, changing and distributing Kemi, including building it into a home
  energy management system (HEMS) and selling that HEMS, is covered by the
  Apache License 2.0, without payment.
- **Charging equipment** is not part of Kemi: any device at a charging point
  that carries the communication with the vehicle (an adapter, a charging
  station, a charge controller), whoever makes it; Chargetronic's SmartPlug is
  one example. Publishing Kemi grants no licence, under Section 3 or by
  implication, to develop, make, sell, import or deploy charging equipment.
  Where such equipment, alone or in combination with Kemi, falls under the
  claims, it needs a licence from Salute Solutions Oy.
- Charging equipment from manufacturers licensed by Chargetronic needs no
  further licence to be used with Kemi.
- **HEMS software** that uses only the local API `/v1` of Kemi and takes no
  part in the communication with the vehicle (optimisation, schedules, tariff
  and grid-limit logic, the link to a VPP) is software, not charging
  equipment. It needs no licence from Salute Solutions Oy.

## Licensing equipment

Manufacturers who want to build or sell charging equipment on this
architecture: cto@chargetronic.fi.
