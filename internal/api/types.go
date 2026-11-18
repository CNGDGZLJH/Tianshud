package api

// 本文件是接口约定（表 2.1）：路由表和请求/响应类型。
// 冻结以后只加不改；要改先在群里说，三个人都同意再改（AGENTS.md 硬性规矩）。

// Route 是一条接口。
type Route struct {
	Method, Path, Doc string
}

// Routes 是表 2.1 的全部接口，docs/api.md 和测试都以它为准。
var Routes = []Route{
	{"POST", "/v1/agents", "创建 Agent：角色、程序、父 Agent、能力表、资源配额"},
	{"GET", "/v1/agents/{id}", "读 ACB"},
	{"POST", "/v1/agents/{id}/signal", "suspend、resume、kill"},
	{"GET", "/v1/agents/{id}/wait", "阻塞到 Agent 结束，返回退出状态"},
	{"POST", "/v1/agents/{id}/llm", "模型调用（“系统调用”）：给上下文视图和新消息，返回回复"},
	{"POST", "/v1/agents/{id}/tool", "工具调用（“系统调用”）：工具名和参数，返回结果句柄"},
	{"POST", "/v1/tasks", "提交任务或派生子任务，带依赖"},
	{"GET", "/v1/tasks/{id}", "任务状态"},
	{"POST", "/v1/ctx/segments", "新建上下文段，返回段 ID"},
	{"GET", "/v1/ctx/segments/{id}", "读段内容（有权限检查）"},
	{"POST", "/v1/agents/{id}/ctx", "修改 Agent 的上下文视图：映射、解除、压缩"},
	{"POST", "/v1/bus/send", "点对点消息"},
	{"POST", "/v1/bus/publish", "发布到主题"},
	{"GET", "/v1/bus/recv", "长轮询收消息"},
	{"PUT", "/v1/board/{key}", "黑板写，带版本号"},
	{"GET", "/v1/board/{key}", "黑板读"},
	{"GET", "/v1/events", "SSE 事件流：状态转换、工具调用、资源事件"},
}

// Error 是统一的错误响应。
type Error struct {
	Error string `json:"error"`
	Path  string `json:"path,omitempty"`
}
