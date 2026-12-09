# Attribution

`internal/protocol`, `internal/jsonutil`, and `internal/httpx/response.go`
are adapted from [jasonxu114514/opencode2api](https://github.com/jasonxu114514/opencode2api),
local revision `3a66bd2` (including upstream `b296a61d0e3ef93b4df58e298be2c4e34e397322`),
with selective hardening absorbed from upstream v1.5.2
(`fc7744a50945244c4bb0e0946c5154d1ced801b1`): Responses assistant-turn joining
and SSE cumulative frame bounds. Zen-specific shaping/rename machinery and
output-budget floors carried over from the earlier adaptation were removed
as unreachable or inapplicable to this gateway's upstream (see
docs/verification.md).
`internal/telemetry/logfile.go` is adapted from upstream v1.5.2's
rotating log file sink (#116).
The original project and this derivative are licensed under GPL-3.0; see LICENSE.
Changes include module imports and OpenCrabs-specific integration. OpenCode's
gateway, identity shaping, account pools, WARP, and administrative server are not used.

The OpenCrabs install protocol was independently implemented from its public
MIT-licensed source, originally at revision `f2aee2ca54fe1636b472361eda0679e6fe0b1a93`
and re-aligned to v0.6.2 at revision `87f84a3546c32efdbd2cdec0d76f41ed5e69e2f1`:
https://github.com/opencrabs/opencrabs/tree/87f84a3546c32efdbd2cdec0d76f41ed5e69e2f1/src/brain/provider

This is an independent compatibility gateway, not an official OpenCrabs product.
