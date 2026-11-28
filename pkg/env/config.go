package env

import (
	rootlog "github.com/domonda/golog/log"
)

// named so the log prefix stays fixed instead of whatever golog derives from the package
var log = rootlog.NewNamedPackageLogger("env")
