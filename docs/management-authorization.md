# 管理面授权与审计边界

本文件记录 cpa-workbuddy 控制面的固定版本路由覆盖、宿主授权依赖和部署门禁。它是静态核验记录，不代表任何已部署 CPA 实例已经满足条件。

## 固定版本

- 插件基线：`c879bc0dd1ebd3a1ab6f8abf5aae1238c1c483ca`（v0.1.6，分支 `fix/workbuddy-risk-controls` 基于此）。
- 宿主静态依赖：`github.com/router-for-me/CLIProxyAPI/v8 v8.0.69`，见 `go.mod`。
- 核验方式：仅读取固定版本源码和本地测试夹具；未连接、未配置、未重试任何真实宿主或上游。

## 已注册路由与方法

插件在 `internal/plugin/runtime.go` 的 `management.register` 响应中宣告以下路径，全部位于 `/v0/management`：

| 方法 | 路径 | 类别 |
| --- | --- | --- |
| GET | `/v0/management/plugins/cpa-workbuddy/status` | 状态 |
| GET | `/v0/management/plugins/cpa-workbuddy/dashboard` | 账号仪表盘 |
| GET | `/v0/management/plugins/cpa-workbuddy/usage` | 用量 |
| POST | `/v0/management/plugins/cpa-workbuddy/usage/reset` | 用量重置 |
| POST | `/v0/management/plugins/cpa-workbuddy/credits` | 配额刷新 |
| POST | `/v0/management/plugins/cpa-workbuddy/checkin` | 手动签到（显式账号） |
| POST | `/v0/management/plugins/cpa-workbuddy/daily-bonus` | 手动成长点亮（显式账号） |
| GET/PUT | `/v0/management/plugins/cpa-workbuddy/settings` | 配置读写 |
| GET | `/v0/management/plugins/cpa-workbuddy/models` | 模型目录 |
| POST | `/v0/management/plugins/cpa-workbuddy/transfer/preview` | 导入预览 |
| POST | `/v0/management/plugins/cpa-workbuddy/transfer/export` | 导出 |
| POST | `/v0/management/plugins/cpa-workbuddy/transfer/import` | 导入 |
| GET | `/v0/resource/plugins/cpa-workbuddy/panel` | 静态前端资源，不返回账号数据 |

固定宿主源码 `internal/api/server_management.go:255-290` 显示管理路由在进入 `ServeManagementHTTP` 前统一套用 `s.mgmt.Middleware()`；资源路由分支位于 `:293-310`。这是该固定版本的静态代码事实，不是部署证据。

## 当前限制

1. 插件 ABI 没有可验证的调用者身份或角色上下文。插件无法区分不同管理密钥持有者，也无法在插件内证明某次调用已经过宿主授权。
2. 因此所有能够调用上述管理路由的主体都拥有同等管理权限；这一限制必须在部署记录中明确写出，不能宣称支持按管理员细分权限。
3. `/v0/resource/plugins/cpa-workbuddy/panel` 只返回嵌入的静态 HTML/CSS/JS，不包含凭证或预渲染账号数据；它不是管理授权，也不能被当作授权证明。
4. 插件没有“解除账号限制”的公开管理入口。风险状态只能按持久化文件人工核验后处置，不在本次范围内新增重置接口。

## 部署门禁

在以下条件全部满足前，不开放管理面，也不开放由管理面触发的写操作：

- CPA 部署版本的管理路由实际启用 `mgmt.Middleware()`，并用固定版本路由表覆盖上表全部方法。
- Management Key 已启用，且仅管理员可达；反向代理和宿主信任边界有书面配置记录。
- 未授权请求在宿主层被拒绝，插件业务回调与状态变更为 0；该结论需用同版本离线路由夹具验证，CI 单测不能替代部署检查。
- 无法确认中间件覆盖时，不注册或关闭相应敏感能力；不能通过插件内部响应替代宿主授权证明。

## 审计事件

管理操作统一发送 `host.log`，`message` 为 `WorkBuddy management operation`，字段仅包含：

- `category`：操作类别（路由后缀，不含查询串）；
- `method`：HTTP 方法；
- `selected`：显式选择的账号数量，不记录账号标识；
- `result`：`ok` 或 `error`；
- `status`：HTTP 状态；
- `trace_id`：本地单调时间生成的追踪号。

不会记录导出正文、Authorization、Management Key、邮箱、原始 UID 或完整请求体。静态 `/panel` 资源请求不记录管理审计事件。
