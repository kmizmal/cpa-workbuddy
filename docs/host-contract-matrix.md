# 宿主契约核验矩阵

本文件是固定版本静态核验记录。它不表示任何已部署 CPA 实例已经满足这些条件，也不替代真实宿主的配置与运行证据。

## 固定版本

- 插件：`c879bc0dd1ebd3a1ab6f8abf5aae1238c1c483ca`（v0.1.6）之上的 `fix/workbuddy-risk-controls` 分支。
- 宿主依赖：`github.com/router-for-me/CLIProxyAPI/v8 v8.0.69`（见 `go.mod`）。
- 方法：只读固定版本源码、仓库内测试和本地合成夹具；未连接、未配置、未向真实宿主或上游发送请求。

## 矩阵

| 操作 / 契约 | 固定版本静态证据 | 结论与门禁 |
| --- | --- | --- |
| 管理路由授权 | `internal/api/server_management.go` 的 `pluginManagementNoRoute`：资源路径走 `pluginResourceNoRoute`；`/v0/management` 路径先检查 `managementAvailable`，再执行 `s.mgmt.Middleware()`，通过后才进入 `ServeManagementHTTP`。 | 静态代码显示中间件位于业务处理之前；实际部署是否启用、路由表是否覆盖全部插件路径仍为 **待确认**。未完成部署核对前不开放管理操作。 |
| 静态面板资源 | 同一文件的 `pluginResourceNoRoute` 单独处理 `/v0/resource/plugins/`。 | 静态资源不是管理授权；不得返回凭证或预渲染账号数据。 |
| 插件错误信封 | `internal/pluginhost/rpc_client.go` 读取 `HTTPStatus`、`RetryAfterSeconds`、`CredentialScoped`；仓库内 `rpc_client_error_test.go` 覆盖 429 等待字段与凭证作用域。 | 插件可声明原生等待字段；宿主实际保留、重试或换号行为 **待确认**。插件侧仍以本地冷却和终止语义兜底。 |
| 执行重试与账号选择 | `sdk/cliproxy/auth/conductor_execution.go` 的 manager 执行路径包含多轮尝试和凭证选择逻辑。 | 静态结构不能证明部署版本的实际重试/换号策略。插件对已限制账号先本地阻断；无法阻止宿主重放时不向该版本开放生产流量。 |
| HTTP 流生命周期 | `internal/pluginhost/host_callbacks.go` 与 `internal/pluginhost/http_bridge.go` 提供打开、读取、关闭及取消回调。 | 关闭与取消由插件显式收尾；宿主隐藏重放或超时差异仍 **待确认**，需固定部署夹具验证。 |

## 待确认项

- Q-01：部署版本对结构化错误、401、403、429 的实际重试与账号路由。
- Q-02：宿主已有的速率、并发及超时边界。
- Q-03：管理路由的实际授权覆盖与 Management Key 配置。
- Q-04 / Q-06：目标站点、版本和功能是否受上游正式支持。
- Q-05：成功 HTTP 状态下的业务错误信封格式。

以上项目在获得部署版本证据前保持 **待确认**；插件不会通过身份模拟、请求改写或探测真实上游来补齐证据。
