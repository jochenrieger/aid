package catalogueworker

import "context"

// InspectPrepared refuses unsupported native filesystem proof without reads.
func InspectPrepared(context.Context, Config, Dependencies) error { return ErrUnsupported }
