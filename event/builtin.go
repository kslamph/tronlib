package event

// builtin.go keeps the explicit built-in entry point. The full generated
// ecosystem table (889 definitions) lives in builtin_gen.go and registers
// itself via init().

// BuiltinTRC20 does nothing: the built-in definitions, TRC-20's Transfer and
// Approval among them, are loaded by package init and every Registry starts
// with them. It remains so that a dependency on the built-ins can be made
// visible at a call site.
func BuiltinTRC20() {}
