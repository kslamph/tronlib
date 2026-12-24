package contract

import "github.com/kslamph/tronlib/v2/event"

// Option configures an Instance. The zero value changes nothing.
type Option struct{ events *event.Registry }

// WithRegistry makes the Instance register its ABI's events, and share code
// family ABIs (UseABIFamily), in r. Instances and receipt readers that should
// see each other's ABIs share one registry; tronlib.Client passes its own.
// Without the option, or with a nil r, the Instance gets a fresh registry of
// its own, which EventRegistry returns.
func WithRegistry(r *event.Registry) Option { return Option{events: r} }
