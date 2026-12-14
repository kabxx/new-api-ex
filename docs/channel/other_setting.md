# 渠道额外设置说明

该配置用于设置一些额外的渠道参数，可以通过 JSON 对象进行配置。主要包含以下设置项：

1. force_format
    - 用于标识是否对数据进行强制格式化为 OpenAI 格式
    - 类型为布尔值，设置为 true 时启用强制格式化

2. proxy_mode
    - 用于选择渠道出站网络模式，可选 `system`、`custom` 或 `direct`
    - `system` 按运行平台使用系统代理：Linux/Unix 使用 New API 进程的 `HTTP_PROXY`、`HTTPS_PROXY` 等环境变量，Windows 使用 Windows 原生系统代理配置
    - Docker 容器属于 Linux/Unix 运行环境，不会自动读取宿主机 Windows 的系统代理；需要宿主机代理时，请选择 `custom` 并填写用户自己的 `host.docker.internal` 等地址
    - `custom` 使用 `proxy` 中指定的代理地址
    - `direct` 不使用应用配置的代理，也不使用平台系统代理
    - `system` 和 `direct` 模式下保存的 `proxy` 会被清空

3. proxy
    - 用于配置 `custom` 模式的网络代理
    - 类型为字符串，支持 `http`、`https`、`socks5` 和 `socks5h` 协议
    - 保存时必须包含协议和主机；仅允许空路径或根路径 `/`，不允许 query 或 fragment
    - SOCKS 代理未填写端口时，运行时使用默认端口 `1080`

4. thinking_to_content
   - 用于标识是否将思考内容`reasoning_content`转换为`<think>`标签拼接到内容中返回
   - 类型为布尔值，设置为 true 时启用思考内容转换

5. auto_test_stream
   - 对应「编辑渠道 → 高级设置 → 路由与覆盖 → 路由策略 → 自动测试请求方式」
   - 用于后台定时检测和自动恢复。省略或设为 `true` 时默认使用流式，设为 `false` 时选择非流式
   - Embeddings、Vertex AI Imagen 和 Bedrock SDK 的 Nova 等探测仍使用非流式，ChatGPT 订阅渠道的普通 Responses 接口始终使用流式

--------------------------------------------------------------

## JSON 格式示例

以下示例使用指定代理模式：

```json
{
    "force_format": true,
    "thinking_to_content": true,
    "proxy_mode": "custom",
    "proxy": "socks5://proxy.example:1080"
}
```

--------------------------------------------------------------

通过调整上述 JSON 配置中的值，可以灵活控制渠道的额外行为，比如是否进行格式化以及使用特定的网络代理。

## 升级兼容性

旧版本会忽略代理地址中的 path、query 和 fragment。为避免升级后中断已有渠道流量，运行时会继续剥离这些遗留后缀，并对同一代理地址每个进程记录一次不含凭证和后缀的警告。该兼容逻辑不会改写数据库；再次保存渠道时必须按上述严格规则修正代理地址。

代理连接使用 30 秒 TCP 拨号超时和 30 秒 KeepAlive；TLS 握手超时为 10 秒。这些超时同样适用于未配置渠道代理的中转请求。
