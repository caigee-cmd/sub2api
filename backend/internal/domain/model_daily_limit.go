package domain

// GroupModelDailyLimit 是分组级「每用户每日模型限额」的一条规则。
//
// Model 是客户端请求的公开模型名（与模型白名单同口径），可含 `*` 通配；
// 同一用户在同一分组内命中同一条规则的所有模型共享一个计数器。
// Requests / Tokens 为 0 表示该维度不限，两者至少有一个大于 0。
// Tokens 统计 input + output + cache creation，不含 cache read。
// Message 是可选的补充提示，会追加在超限错误信息后面（如引导升级套餐）。
type GroupModelDailyLimit struct {
	Model    string `json:"model"`
	Requests int64  `json:"requests,omitempty"`
	Tokens   int64  `json:"tokens,omitempty"`
	Message  string `json:"message,omitempty"`
}
