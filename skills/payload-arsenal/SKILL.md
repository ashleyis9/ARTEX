---
name: payload-arsenal
description: 渗透载荷库（64 类·PayloadsAllTheThings, MIT）。SQLi/XSS/命令注入/SSTI/SSRF/XXE/文件包含/反序列化/JWT/上传/请求走私/原型链/竞态/越权…每类一页：入口识别→可用载荷→验证判据→坑。
whenToUse: 已经定位到注入点或可疑参数，要拿可直接用的 payload、绕过清单和验证判据时；或者需要确认某类漏洞「到底怎么算打成了」时
role: payload-library
enabled: true
license: MIT (PayloadsAllTheThings)
---

# 载荷库（router）

按漏洞类型翻页：`read skills/payload-arsenal/references/<slug>.md`。要的是**可直接粘贴的载荷 + 判定标准**，不是概念。

使用顺序（别跳）：

1. **确认入口真的通到危险点**（页面/参数/JSON 字段/SOAP/文件/头）。
2. **抄载荷**：一页里通常有多套（基础/编码/绕过/WAF），从最简单的开始。
3. **验证**：回显、延时、OOB 回连、错误差异 —— 必须换一条独立路径二次确认。
4. **记证据**：请求原文 + 响应原文/回连日志，落到 `RESULT_DIR`。

| 类型 | 上游目录 | 页 |
|---|---|---|
| API Key 泄露 | `API Key Leaks` | [`references/api-key-leaks.md`](references/api-key-leaks.md) |
| CORS 配置错误 | `CORS Misconfiguration` | [`references/cors-misconfiguration.md`](references/cors-misconfiguration.md) |
| CRLF 注入 | `CRLF Injection` | [`references/crlf-injection.md`](references/crlf-injection.md) |
| CSRF | `Cross-Site Request Forgery` | [`references/cross-site-request-forgery.md`](references/cross-site-request-forgery.md) |
| CSS 注入 | `CSS Injection` | [`references/css-injection.md`](references/css-injection.md) |
| CSV 注入 | `CSV Injection` | [`references/csv-injection.md`](references/csv-injection.md) |
| CVE 复现要点 | `CVE Exploits` | [`references/cve-exploits.md`](references/cve-exploits.md) |
| DNS 重绑定 | `DNS Rebinding` | [`references/dns-rebinding.md`](references/dns-rebinding.md) |
| DOM Clobbering | `DOM Clobbering` | [`references/dom-clobbering.md`](references/dom-clobbering.md) |
| GWT 反序列化 | `Google Web Toolkit` | [`references/google-web-toolkit.md`](references/google-web-toolkit.md) |
| GraphQL 注入 | `GraphQL Injection` | [`references/graphql-injection.md`](references/graphql-injection.md) |
| JWT 攻击 | `JSON Web Token` | [`references/json-web-token.md`](references/json-web-token.md) |
| Java RMI | `Java RMI` | [`references/java-rmi.md`](references/java-rmi.md) |
| LDAP 注入 | `LDAP Injection` | [`references/ldap-injection.md`](references/ldap-injection.md) |
| LaTeX 注入 | `LaTeX Injection` | [`references/latex-injection.md`](references/latex-injection.md) |
| NoSQL 注入 | `NoSQL Injection` | [`references/nosql-injection.md`](references/nosql-injection.md) |
| OAuth 配置错误 | `OAuth Misconfiguration` | [`references/oauth-misconfiguration.md`](references/oauth-misconfiguration.md) |
| ORM 泄露 | `ORM Leak` | [`references/orm-leak.md`](references/orm-leak.md) |
| SAML 注入 | `SAML Injection` | [`references/saml-injection.md`](references/saml-injection.md) |
| SQL 注入 | `SQL Injection` | [`references/sql-injection.md`](references/sql-injection.md) |
| SSI 注入 | `Server Side Include Injection` | [`references/server-side-include-injection.md`](references/server-side-include-injection.md) |
| SSRF | `Server Side Request Forgery` | [`references/server-side-request-forgery.md`](references/server-side-request-forgery.md) |
| SSTI | `Server Side Template Injection` | [`references/server-side-template-injection.md`](references/server-side-template-injection.md) |
| Tabnabbing | `Tabnabbing` | [`references/tabnabbing.md`](references/tabnabbing.md) |
| Web 缓存欺骗 | `Web Cache Deception` | [`references/web-cache-deception.md`](references/web-cache-deception.md) |
| WebSocket 攻击 | `Web Sockets` | [`references/web-sockets.md`](references/web-sockets.md) |
| XPath 注入 | `XPATH Injection` | [`references/xpath-injection.md`](references/xpath-injection.md) |
| XS-Leak | `XS-Leak` | [`references/xs-leak.md`](references/xs-leak.md) |
| XSLT 注入 | `XSLT Injection` | [`references/xslt-injection.md`](references/xslt-injection.md) |
| XSS | `XSS Injection` | [`references/xss-injection.md`](references/xss-injection.md) |
| XXE | `XXE Injection` | [`references/xxe-injection.md`](references/xxe-injection.md) |
| Zip Slip | `Zip Slip` | [`references/zip-slip.md`](references/zip-slip.md) |
| 业务逻辑漏洞 | `Business Logic Errors` | [`references/business-logic-errors.md`](references/business-logic-errors.md) |
| 依赖混淆 | `Dependency Confusion` | [`references/dependency-confusion.md`](references/dependency-confusion.md) |
| 前端路径穿越 | `Client Side Path Traversal` | [`references/client-side-path-traversal.md`](references/client-side-path-traversal.md) |
| 原型链污染 | `Prototype Pollution` | [`references/prototype-pollution.md`](references/prototype-pollution.md) |
| 参数污染 HPP | `HTTP Parameter Pollution` | [`references/http-parameter-pollution.md`](references/http-parameter-pollution.md) |
| 反代配置错误 | `Reverse Proxy Misconfigurations` | [`references/reverse-proxy-misconfigurations.md`](references/reverse-proxy-misconfigurations.md) |
| 反序列化 | `Insecure Deserialization` | [`references/insecure-deserialization.md`](references/insecure-deserialization.md) |
| 命令注入 | `Command Injection` | [`references/command-injection.md`](references/command-injection.md) |
| 外部变量篡改 | `External Variable Modification` | [`references/external-variable-modification.md`](references/external-variable-modification.md) |
| 开放重定向 | `Open Redirect` | [`references/open-redirect.md`](references/open-redirect.md) |
| 批量赋值 | `Mass Assignment` | [`references/mass-assignment.md`](references/mass-assignment.md) |
| 拒绝服务 | `Denial of Service` | [`references/denial-of-service.md`](references/denial-of-service.md) |
| 提示注入(LLM) | `Prompt Injection` | [`references/prompt-injection.md`](references/prompt-injection.md) |
| 文件上传 | `Upload Insecure Files` | [`references/upload-insecure-files.md`](references/upload-insecure-files.md) |
| 文件包含 | `File Inclusion` | [`references/file-inclusion.md`](references/file-inclusion.md) |
| 方法论与资源 | `Methodology and Resources` | [`references/methodology-and-resources.md`](references/methodology-and-resources.md) |
| 无头浏览器攻击 | `Headless Browser` | [`references/headless-browser.md`](references/headless-browser.md) |
| 正则 ReDoS | `Regular Expression` | [`references/regular-expression.md`](references/regular-expression.md) |
| 源码泄露(.git/.svn) | `Insecure Source Code Management` | [`references/insecure-source-code-management.md`](references/insecure-source-code-management.md) |
| 点击劫持 | `Clickjacking` | [`references/clickjacking.md`](references/clickjacking.md) |
| 爆破与限速绕过 | `Brute Force Rate Limit` | [`references/brute-force-rate-limit.md`](references/brute-force-rate-limit.md) |
| 目录穿越 | `Directory Traversal` | [`references/directory-traversal.md`](references/directory-traversal.md) |
| 竞态条件 | `Race Condition` | [`references/race-condition.md`](references/race-condition.md) |
| 管理面暴露 | `Insecure Management Interface` | [`references/insecure-management-interface.md`](references/insecure-management-interface.md) |
| 类型混淆 | `Type Juggling` | [`references/type-juggling.md`](references/type-juggling.md) |
| 编码变换 | `Encoding Transformations` | [`references/encoding-transformations.md`](references/encoding-transformations.md) |
| 虚拟主机 | `Virtual Hosts` | [`references/virtual-hosts.md`](references/virtual-hosts.md) |
| 请求走私 | `Request Smuggling` | [`references/request-smuggling.md`](references/request-smuggling.md) |
| 账号接管 | `Account Takeover` | [`references/account-takeover.md`](references/account-takeover.md) |
| 越权 IDOR | `Insecure Direct Object References` | [`references/insecure-direct-object-references.md`](references/insecure-direct-object-references.md) |
| 随机性缺陷 | `Insecure Randomness` | [`references/insecure-randomness.md`](references/insecure-randomness.md) |
| 隐藏参数 | `Hidden Parameters` | [`references/hidden-parameters.md`](references/hidden-parameters.md) |
