package app

import (
	"expvar"
	"time"

	"github.com/ixugo/goddd/domain/version/versionapi"
)

// SetBuildInfo initializes metadata used by /health and version checks.
// Both executable entry points must use the same database migration revision.
func SetBuildInfo(version, branch, hash, buildTime string) {
	expvar.NewString("version").Set(version)
	expvar.NewString("git_branch").Set(branch)
	expvar.NewString("git_hash").Set(hash)
	expvar.NewString("build_time").Set(buildTime)
	expvar.Publish("timestamp", expvar.Func(func() any { return time.Now().Format(time.DateTime) }))

	// 如果需要执行表迁移，递增此版本号和表更新说明
	versionapi.DBVersion = "0.0.27"
	versionapi.DBRemark = "gb28181 channel ptz support"
}
