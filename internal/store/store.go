// Package store 封装 SQLite（WAL 模式）：ACB 日志、检查点、审计、消息都存在这里。
//
// 负责人：刘金河。
// 骨架：这里只给出接口，负责人可以整体改写。SQLite 驱动由负责人选定
// （纯 Go 的 modernc.org/sqlite 不需要 cgo，交叉编译和 openEuler 上部署都简单）。
package store

// Store 是持久化层。tianshud 崩溃重启后从这里恢复状态（3.6 节）。
type Store interface {
	// Append 追加一条日志记录，kind 是记录类型（acb、audit、msg……），v 会被编码成 JSON。
	Append(kind string, v any) error
	// Close 关闭数据库。
	Close() error
}
