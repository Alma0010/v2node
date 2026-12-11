# v2node

基於 [gunzi-666/v2node](https://github.com/gunzi-666/v2node) 的節點服務端，適用於支援 v2node API 的面板。此版本加入 AnyTLS 內建 404、可靠流量上報、連線取證和測活觀察，並支援 GitHub 反代下載。

[安裝](#安裝) · [更新](#更新) · [常用命令](#常用命令) · [功能](#功能) · [排錯](#排錯) · [開發](#開發)

## 安裝

以 root 執行，預設使用 GitHub 反代下載：

```bash
curl -fL \
  https://v4.gh-proxy.org/https://raw.githubusercontent.com/Alma0010/v2node/main/script/install.sh \
  -o /tmp/v2node-install.sh &&
bash /tmp/v2node-install.sh --proxy &&
v2node update_shell --proxy
```

<details>
<summary>GitHub 直連安裝</summary>

```bash
curl -fL \
  https://raw.githubusercontent.com/Alma0010/v2node/main/script/install.sh \
  -o /tmp/v2node-install.sh &&
bash /tmp/v2node-install.sh --direct &&
v2node update_shell --direct
```

</details>

首次安裝時依提示填寫面板資訊；已有配置會保留。安裝腳本會重建服務啟動檔，使用自訂服務設定時請先記錄原設定。

## 更新

```bash
v2node update && v2node update_shell
```

更新時按提示選擇版本，直接按 Enter 使用最新正式版。也可用 `v2node update v0.4.17` 指定版本；可用版本與更新內容見 [Releases](https://github.com/Alma0010/v2node/releases)。

安裝及更新沿用上次選擇的下載線路；加上 `--proxy` 或 `--direct` 可切換線路，也可用 `--proxy=https://proxy.example/` 指定 HTTPS 反代。

## 常用命令

| 命令 | 用途 |
| --- | --- |
| `v2node` | 開啟管理選單 |
| `v2node status` | 查看服務狀態 |
| `v2node start` / `v2node stop` | 啟動或停止服務 |
| `v2node restart` | 重啟服務 |
| `v2node log` | 查看日誌 |
| `v2node version` | 查看版本 |
| `v2node enable` / `v2node disable` | 設定開機自啟 |
| `v2node generate` | 重新生成配置 |
| `v2node uninstall` | 卸載 |

常用檔案：

| 路徑 | 用途 |
| --- | --- |
| `/etc/v2node/config.json` | 節點配置 |
| `/usr/local/v2node/v2node` | 節點程式 |
| `/usr/local/v2node/geoip.dat`、`geosite.dat` | 路由資料 |
| `/etc/v2node/download-proxy` | 保存的下載線路 |
| `/var/log/v2node.log` | OpenRC 服務日誌 |
| `/var/lib/v2node/traffic` | 待上報流量批次 |

## 功能

### 可靠流量上報

節點先將流量批次寫入磁碟，再上報支援批次協議的面板；斷線後可使用批次 ID 重送，避免重複計費。正常停止時會保存尚未上報的流量。

舊面板的回覆若無法確認，待核對批次會保存在 `/var/lib/v2node/traffic`。核對面板記錄後，先停止節點，再按實際節點 ID 和批次 ID 處理：

```bash
v2node stop
/usr/local/v2node/v2node traffic list --node 12

# 面板已入帳
/usr/local/v2node/v2node traffic resolve --node 12 --batch 批次ID --decision applied --confirm

# 面板未入帳
/usr/local/v2node/v2node traffic resolve --node 12 --batch 批次ID --decision retry --confirm
v2node start
```

不同面板使用相同節點 ID 時，可加 `--api-host` 指定面板。自訂配置路徑可用 `-c` 指定；也可在對應 `Nodes` 設定 `TrafficCacheDir` 修改批次目錄。

### 測活觀察與連線取證

相容面板可下發觀察開關、目標和指紋規則。節點上報連線元資料及可取得的指紋，供面板查詢；規則更新無需重啟代理。採集使用有上限的記憶體佇列，不保存通訊內容。

### AnyTLS 內建 404

AnyTLS 使用 TCP + TLS 時，對未認證的 HTTP 請求回傳固定的 nginx 樣式 404。既有證書與正常代理連線照常使用。

如需關閉，在對應 `Nodes` 項目中加入 `"AnyTLSRejectHTTP": false`。可用 `AnyTLSMaxPendingAuth` 調整同時等待認證的連線上限（1–65535，預設 128）。

### REALITY 相容性

REALITY 採用 [wyx2685/REALITY](https://github.com/wyx2685/REALITY) 的 X25519 相容實作，支援傳統與 ML-KEM ClientHello。

## 排錯

先查看服務狀態與日誌：

```bash
v2node status
v2node log
```

Alpine 可查看 `/var/log/v2node.log`。如果找不到 `geoip.dat` 或 `geosite.dat`，請使用目前的安裝腳本重新安裝所需版本，腳本會補齊資料檔並保留節點配置。

## 開發

使用 `go.mod` 指定的 Go 版本：

```bash
GOEXPERIMENT=jsonv2 go build ./...
GOEXPERIMENT=jsonv2 go test ./...
python3 -m unittest discover -s tests -v
```

核心來源及版本固定於 [go.mod](go.mod)。發佈時在 GitHub Actions 的 **Build and Release** 工作流填入版本號；測試與平台構建完成後會建立 Release。
