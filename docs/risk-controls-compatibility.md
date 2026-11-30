# WorkBuddy 风控：宿主契约与上线门禁

核对日期：2026-11-30。插件原生 ABI 1、JSON schema 10；本页核对的是 `go.mod` 锁定的 CLIProxyAPI v8.0.69 源码，并非部署实例的版本或配置证明。未登录、未请求 WorkBuddy 上游，未验证商业授权或私有协议；所有线上放行项保持待确认。

| 项目 | 已核对的固定版本证据 | 上线前需要的证据与处理 |
| --- | --- | --- |
| Q-01 终止错误、重放与换号 | 原生 RPC 接收 HTTP 状态、等待时间和凭证作用域：[rpc_client.go](https://github.com/router-for-me/CLIProxyAPI/blob/v8.0.69/internal/pluginhost/rpc_client.go#L452-L463)。宿主调度可按配置再次执行或选择其他凭证：[conductor_execution.go:220–248](https://github.com/router-for-me/CLIProxyAPI/blob/v8.0.69/sdk/cliproxy/auth/conductor_execution.go#L220-L248)、[341–406](https://github.com/router-for-me/CLIProxyAPI/blob/v8.0.69/sdk/cliproxy/auth/conductor_execution.go#L341-L406)。插件只能约束自己的提交次数；字段被解析不等于宿主遵循终止语义。 | CPA 维护者提供固定部署提交、最终配置，用离线合成账号断言终止错误不重放、不换号；分别测普通执行、流开始前与已输出后失败、401/403/429 和等待字段。不能保证时勿接生产流量。 |
| Q-02 限流、并发、截止及 HTTP 生命周期 | 宿主有上下文关联的 HTTP 操作、取消和流关闭回调：[host_callbacks.go](https://github.com/router-for-me/CLIProxyAPI/blob/v8.0.69/internal/pluginhost/host_callbacks.go#L200-L335)。桥接会应用重定向策略；脱除跨源凭证头不等于禁止重定向或保证只发送一次：[http_bridge.go](https://github.com/router-for-me/CLIProxyAPI/blob/v8.0.69/internal/pluginhost/http_bridge.go#L515-L549)。 | CPA 维护者记录实际入口上限、超时、流收尾、传输层重试及重定向语义；插件和宿主两层分别计数。共享护栏未证实前只能评估单活。 |
| Q-03 管理路由授权 | 固定版管理路由先做可用性检查和 `s.mgmt.Middleware()`；资源入口独立：[server_management.go](https://github.com/router-for-me/CLIProxyAPI/blob/v8.0.69/internal/api/server_management.go#L255-L310)。[插件注册表](../internal/plugin/runtime.go#L215-L297) 不自行授予业务权限。 | CPA 维护者和安全评审逐条验证固定部署路由、未认证／错误密钥以及成功控制组；确认面板和反代不绕过保护。缺证据不开放业务管理路由，不启用依赖其授权的自动恢复或批量写入。 |
| Q-04 / Q-06 上游支持与身份 | 请求构造只能说明代码发送了什么，不能证明站点、客户端身份、功能或版本受支持。本次无上游正式规范或确认。 | 集成负责人提供上游正式接口或书面范围，注明站点、功能、版本和有效期。未确认不发布，明确不支持则禁用。渠道或版本拒绝是终止结果，不通过更换身份、改写或换号继续。 |
| Q-05 HTTP 2xx 的业务信封 | 合成测试可验证正常协议及不明确结构的处理，不能证明上游 2xx 错误形态。未知结构不是成功或账号限制证据。 | 集成负责人提供版本化契约或经授权脱敏的样例，分别验证 Chat Completions 和 Messages 的 JSON／SSE 边界。未确认格式保持安全失败，不探测。 |

验证记录应包含宿主版本、配置摘要、操作、输入错误类、插件结果与 HTTP 状态、等待时间、同一逻辑请求的宿主尝试次数及作用域、管理授权结论、证据、责任人和日期。不记录令牌、请求正文、上游完整响应或原始账号信息。缺部署证据的结论不得标为通过。
