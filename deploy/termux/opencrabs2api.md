# opencrabs2api Termux 部署指南与命令参考

## 1. 架构与目录

- 服务根目录: `~/opencrabs2api`
- 二进制文件: `~/opencrabs2api/bin/opencrabs2api`
- 配置文件: `~/opencrabs2api/config.json`
- 运行状态及日志: `~/opencrabs2api/state/`
  - 日志文件: `~/opencrabs2api/state/server.log`
  - PID 文件: `~/opencrabs2api/state/server.pid`
- 共享配置与库: `~/.config/opencrabs2api/lib.sh`
- OpenCrabs 凭证: `~/.opencrabs/keys.toml`

## 2. 快捷管理命令

| 命令 | 说明 |
| :--- | :--- |
| `opencrabs2api-start` | 后台启动服务并校验健康检查 |
| `opencrabs2api-stop` | 停止服务 |
| `opencrabs2api-restart` | 重启服务 |
| `opencrabs2api-status` | 查看服务运行状态、监听地址与模型数量 |
| `opencrabs2api-tail-log` | 实时查看运行日志 (支持 `opencrabs2api-tail-log -n 100`) |
| `opencrabs2api-key` | 输出本地生效的 API Key |

## 3. API 访问地址

- 本机访问: `http://127.0.0.1:8088/v1`
- 局域网访问: `http://192.168.0.16:8088/v1`
- 协议模式: `native`
- 支持模型: `deepseek-v4.1-flash`, `claude-opencrabs`, `claude-opus-5`
- 认证头: `Authorization: Bearer <api-key>`
