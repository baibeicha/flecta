// Package trectacore integrates github.com/baibeicha/trectacore into a flecta
// application container.
//
// Register the module via Enable() or Module(...) to bind the optional "trecta"
// configuration section (falling back to trectacore.DefaultConfig), expose
// *Service and *trectacore.Engine in DI, forward engine egress events to
// flecta/events.Bus, register a "trectacore" readiness check in
// flecta/web/health.Registry, and shut down the engine cleanly on app stop.
//
// Extended transports (trectacore/xtransports) are intentionally not imported
// by this package so services do not pull gvisor or utls unless they opt in
// via WithRegistryHook or WithTransportRegistry.
package trectacore
