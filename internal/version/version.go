// Package version 记录天枢的版本号，构建时可以用 -ldflags 覆盖。
package version

// Version 是当前版本；make build 会用 git describe 的结果覆盖它。
var Version = "0.0.0-dev"
