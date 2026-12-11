// Package wire 提供将 *bootstrap.Runtime 核心公开字段展开注入 Google Wire 依赖图的可选桥接集合。
package wire

import (
	"github.com/Servora-Kit/servora/bootstrap"
	"github.com/google/wire"
)

// ProviderSet 将 *bootstrap.Runtime 的核心公开字段展开注入到 Google Wire 依赖图中。
var ProviderSet = wire.NewSet(
	wire.FieldsOf(new(*bootstrap.Runtime),
		"App",
		"Obs",
		"Config",
		"Logger",
		"Metrics",
		"Registrar",
		"Discovery",
	),
)
