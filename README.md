# 从`twitter`,`pixiv`,`bilibili`抓取图片

## demo

[@get_album_bot](https://t.me/get_album_bot)

## 功能

pixiv 抓取拥有以下参数

- `+${pages}` 获取指定图片

_支持`+1`, `+1,2,5`, `+1-3`_

- `-all` 去除简介与 tag
- `-des` 去除简介
- `-tag` 去除 tag
- `-o` 仅发送原图文件
- `-O` 发送原图文件

分页可与其他参数一同使用, 如 `+4 -des`

<details>
<summary>例</summary>

## 分页

```text
https://www.pixiv.net/artworks/134040248 +2
```

![](images/1-telegram-pixiv-pages-example.png)

## 去除所有信息

```text
lhttps://www.pixiv.net/artworks/134254939 -all
```

![](/images/2-telegram-pixiv-pages-example.png)

## 去除简介

```text
https://www.pixiv.net/artworks/134204905 -des
```

![](/images/3-telegram-pixiv-pages-example.png)

## 去除 tag

```text
https://www.pixiv.net/artworks/136673706 -tag
```

![](/images/4-telegram-pixiv-pages-example.png)

## 混合使用

```text
https://www.pixiv.net/artworks/134040248 +3 -des
```

![](/images/5-telegram-pixiv-pages-example.png)

## 仅获取原图

```text
https://www.pixiv.net/artworks/84795129 -o
```

![](/images/6-telegram-pixiv-pages-example.png)

</details>

## E-Hentai / ExHentai / nHentai 画廊解析

支持直接发送以下画廊链接, 通过独立后端 `gallery-backend` 抓取并托管图片, 再发布为 Telegraph 阅读页：

- `https://e-hentai.org/g/{gid}/{token}/`
- `https://exhentai.org/g/{gid}/{token}/`
- `https://nhentai.net/g/{id}/`

附加参数：
- `+1-20` / `+1,2,5`: 仅抓取指定页码
- `-tag`: 不在 Telegraph 页面中显示标签
- `-r` / `-refresh` / `-edit`: 强制重新抓取并二次编辑已发布的 Telegraph 页面

二次编辑支持:
- 机器人会自动创建(或使用 `.env` 中的 `TELEGRAPH_ACCESS_TOKEN`)并将 `access_token` 及每个已发布页面的 `path` 与 `access_token` 持久化保存在 `telegraph_store.json` 中
- 点击机器人回复消息下的 `重新抓取并更新` 按钮, 或使用 `/tgedit <链接> <新标题>`, `/tgedit refresh <链接>`即可更新画廊
- 在 `.env` 中配置 `ADMIN_IDS` 后, 管理员可在私聊中使用 `/tgauth` 获取登录链接手动编辑

## 搭建

请在 `.env` 中配置 `TOKEN`与代理(如需, 支持 `socks5`, `http`, `https`)以及 `GALLERY_BACKEND_URL`

`PHPSESSID`为pixiv鉴权使用, 获取 R18 图需要
