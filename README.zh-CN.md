<!-- markdown-translator:aebbeda4fb770c6b725260f65e282d77d066d1f6876765a3319051f41e9085b8 -->
<p align="center">
  <img src="./docs/banner.svg" alt="gemini-web2api" width="100%" />
</p>

<p align="center">
  <a href="https://github.com/Hau04/gemini-web2api/actions"><img src="https://img.shields.io/github/actions/workflow/status/Hau04/gemini-web2api/build-windows.yml?style=flat-square&label=CI" alt="CI" /></a>
  <a href="./Dockerfile"><img src="https://img.shields.io/badge/Docker-Ready-2496ED?style=flat-square&logo=docker&logoColor=white" alt="Docker" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-MIT-22c55e?style=flat-square" alt="License" /></a>
</p>

<p align="center">
  <strong>English</strong> · <a href="./README.zh-CN.md">简体中文</a>
</p>

一个自托管的 Go 网关**双子座消费者**(`gemini.google.com`） 和**双子座企业**(`vertexaisearch.cloud.google.com`) 网络会话到**开放人工智能**和**谷歌双子座**兼容的 API — 具有**多账户隔离**和一个内置的**网页图形用户界面**.

## 特征

* **OpenAI 和 Gemini API**—`/v1/chat/completions`,`/v1/responses`,`/v1/images/generations`,`/v1/videos/generations`， 和`/v1beta/models/*`.
* **多账户隔离**— 在一个容器中运行多个 Gemini 帐户，其中包含通过 URL 选择的独立 cookie、会话和模板（`/a/<account_id>/v1`).
* **客户经理 GUI (`/ui`)**— 添加/删除帐户、粘贴或上传`cookie.json`、监控实时 cookie 状态并复制每个帐户的 API URL。
* **直接模式 + Chrome Bridge**— 通过同步 cookie 无头处理请求，并带有可选的 Chrome MV3 扩展（`extension/`）用于自动同步和回退。
* **工具和多式联运**— 支持函数调用、视觉/文件附件和流式 SSE。
* **轻量级 Docker 镜像**— 单个静态 Go 二进制文件`scratch`容器。

## 快速入门（Docker）

```bash
git clone https://github.com/Hau04/gemini-web2api.git
cd gemini-web2api
cp config.example.json config.json
mkdir -p data accounts
docker compose up -d --build
```

* **API 基址：** `http://localhost:8081/v1`
* **客户经理图形用户界面：** `http://localhost:8081/ui`

## 设置程序

### 1. 连接 Cookie（选择一项）

* **Chrome 扩展程序（推荐）：**
  1. 打开`chrome://extensions`， 使能够**开发者模式**， 和**装载已拆封的货物**→ 选择`extension/`.
  2. 在 Chrome 中登录 Gemini。
  3. 打开扩展弹出窗口，设置您的**服务器地址**（以及可选的**账户ID**/**桥令牌**），然后单击**立即保存并同步**.
* **通过 Web GUI 手动操作：**
  1. 打开`http://localhost:8081/ui`.
  2. 点击**更新 Cookie**在帐户上并粘贴或上传您的`cookie.json`.

### 2. 添加多个隔离账户

1. 打开`http://localhost:8081/ui`然后单&#x51FB;**+ 添加帐户**（例如`work`,`personal`).
2. 上传/粘贴该帐户的 Cookie（或从单独的 Chrome 配置文件与其同步**账户ID**放）。
3. 将每个客户端指向其专用 URL：

|账户 | OpenAI 基本 URL |谷歌基本网址|
| :--- | :--- | :--- |
|`default`|`http://localhost:8081/v1`|`http://localhost:8081/v1beta`|
|`work`|`http://localhost:8081/a/work/v1`|`http://localhost:8081/a/work/v1beta`|

### 3. 测试API

```bash
curl http://localhost:8081/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer sk-gemini" \
  -d '{"model":"gemini-3.6-flash","messages":[{"role":"user","content":"Hello!"}]}'
```

## 型号

询问`GET /v1/models`随时查看实时列表，或使用以下任何型号 ID：

|型号 ID |别名 |笔记|
| :--- | :--- | :--- |
|`gemini-4-neon`|`neon`,`gemini-4-neon-thinking`|前沿模型（Gemini 4 Neon）|
|`gemini-4-hydrogen`|`hydrogen`|高速前沿执行（Gemini 4 Hydrogen）|
|`gemini-4-argon`|`argon`,`gemini-4`|复杂任务的前沿模型 (Gemini 4 Argon) |
|`gemini-4-carbon`|`carbon`| Frontier 型号 (Gemini 4 Carbon) |
|`gemini-3.8-flash`| — |最新全能Flash模型|
|`gemini-3.7-flash`| — |全能Flash模型|
|`gemini-3.6-flash`|`gemini-3.5-flash`|默认全能Flash模型|
|`gemini-3.5-flash-thinking`| — |深度思考模式（~20k 字符输出）|
|`gemini-3.5-flash-thinking-lite`| — |动态适应性思维|
|`gemini-3.1-pro`|`gemini-3.1-pro-enhanced`|专业版（需要登录 cookie）|
|`gemini-2.5-pro`| - |双子座2.5 Pro |
|`gemini-flash-lite`| — |轻量化快模|
|`gemini-auto`| — |汽车选型|

**可选后缀：**&#x9644;加`@think=0..4`(`0`最深，`4`最浅），`@new`， 或者`@continue`（例如`gemini-4-hydrogen@think=0@new`).

## 关键配置（`config.json`)

|关键|描述 |
| :--- | :--- |
|`port`|服务器端口（默认`8081`) |
|`api_keys`| API 密钥`/v1/*`和`/v1beta/*`（空=打开）|
|`bridge_token`|共享秘密保护`/bridge/*`和`/api/accounts/*`|
|`cookie_file`|默认帐户 cookie 路径（例如`/app/data/cookie.json`) |
|`default_model`|未指定时的后备模型（`gemini-3.6-flash`) |
|`proxy`|可选 HTTP/HTTPS/SOCKS5 代理 |

看[`config.example.json`](./config.example.json)对于所有选项。

## 执照

[和](./LICENSE)— 仅供个人和教育用途。不隶属于谷歌。
