---
name: lol-arsenal
description: 白利用速查（GTFOBins 458 个 Linux 二进制 + LOLBAS 490 条 Windows 命令·GPL-3.0）。拿到低权限 shell 后，用系统自带二进制做提权/读写/下载/反弹，不落地新文件。
whenToUse: 已经拿到本地 shell 要提权或维持访问；要在目标上做文件读写/下载/反弹但不想引入新二进制；蓝队检测严、落地工具容易被抓时
role: local-arsenal
enabled: true
license: GPL-3.0 (GTFOBins, LOLBAS)
---

# 白利用速查（router）

| 平台 | 页 | 怎么用 |
|---|---|---|
| Linux | [`references/gtfobins-linux.md`](references/gtfobins-linux.md) | 先 `sudo -l` / `find / -perm -4000` / `getcap -r /` 摸权限面，再按能力查表 |
| Windows | [`references/lolbas-windows.md`](references/lolbas-windows.md) | 按要做的动作（执行/下载/压缩/复制/ADS）找系统自带二进制 |

纪律：白利用的价值是「不新增文件、不触发落地检测」，所以**优先用目标本来就有的二进制**；命令里的 `{PATH}`/`{REMOTEURL}` 是占位符，替换成真实路径。用完把改动的项还原（计划任务、注册表、临时文件）。
