# v2node

基於 [gunzi-666/v2node](https://github.com/gunzi-666/v2node) 的節點服務端，加入 **AnyTLS 內建 404、GitHub 反代下載**，保留上游的入口多 IP 修正與 AnyTLS UDP 空閒回收。REALITY 舊客戶端相容採用 [wyx2685/REALITY](https://github.com/wyx2685/REALITY) 的上游實作。

需搭配支援 v2node API 的面板，例如 [修改版 V2Board](https://github.com/wyx2685/v2board)。

[安裝](#安裝) · [更新與版本](#更新與版本) · [常用命令](#常用命令) · [功能說明](#功能說明) · [啟動排錯](#啟動排錯) · [開發與發佈](#開發與發佈)

## 安裝

以 **root** 執行。以下命令使用目前的安裝／管理腳本，節點程式從本倉庫的最新正式 Release 下載。

**使用 `v4.gh-proxy.org` 反代：**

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

首次安裝可依提示設定面板；已有 `/etc/v2node/config.json` 會保留。安裝腳本會重建服務啟動檔，有自訂啟動參數或服務設定時，請先備份並核對。

<details>
<summary>首次安裝時傳入面板參數</summary>

先下載上方安裝腳本，再執行：

```bash
bash /tmp/v2node-install.sh --proxy \
  --api-host https://panel.example.com \
  --node-id 1 \
  --api-key YOUR_API_KEY
```

這些參數用於首次建立配置；已有配置不會被覆蓋。完成後執行 `v2node update_shell --proxy` 同步目前的管理腳本。

</details>

## 更新與版本

更新節點後，同步目前的管理腳本：

```bash
v2node update && v2node update_shell
```

兩個命令均沿用先前保存的下載線路。也可指定線路或版本：

| 操作 | 命令 |
| --- | --- |
| 使用反代更新 | `v2node update --proxy && v2node update_shell --proxy` |
| 使用直連更新 | `v2node update --direct && v2node update_shell --direct` |
| 更新至指定版本 | `v2node update v0.4.13 --proxy && v2node update_shell --proxy` |
| 只更新管理腳本 | `v2node update_shell` |

版本號請使用本倉庫 [Releases](https://github.com/Alma0010/v2node/releases) 中實際存在的版本。若需要重新安裝指定版本，使用上方下載的目前安裝腳本：

```bash
bash /tmp/v2node-install.sh v0.4.13 --proxy && v2node update_shell --proxy
```

安裝時，管理腳本會先從對應的 Release 標籤下載，並自動修復舊版更新問題；`update_shell` 再同步 `main` 的維護修正。v0.4.9 已包含 Alpine／OpenRC 與 GeoIP／Geosite 安裝修正；從 v0.4.8 重新安裝時，請使用本文開頭的目前安裝腳本。

### v0.4.17 更新

- 相容面板可管理測活目標與指紋組合；節點沿用既有策略輪詢更新規則，不需要為變更規則重啟代理。舊版面板與節點仍使用原有格式。
- 對指定目標收集可取得的外層及內層 JA4；AnyTLS 自報名稱只保留 SHA-256 摘要，常見名稱可能被猜測。沒有取得的指紋不代表未命中。
- 規則結果僅作人工排查，不會自動封禁。佇列維持記憶體上限，上報按容量分批；解析內層握手只使用原有嗅探緩衝，不保存通訊內容。

### v0.4.13 更新

- 觀察範圍增加圖片中列出的特定目的 IP／埠組合；IP 可能變動或有正常用途，不是專用回顯地址的驗證清單。
- 已啟用觀察的 TCP/TLS 入站可記錄部分 ClientHello 欄位雜湊及連線識別碼；AnyTLS 只上報客戶端名稱是否存在，不保存名稱原文。
- 這不是完整 JA3／JA4，也不判定是否為 Go 原生 TLS；自報名稱與目的均可偽造，觀察不會自動封禁。

### v0.4.12 更新

- 新增可由相容面板選擇啟用的測活目標觀察，預設關閉；節點只上報少量指定目標的連線元資料，不記錄流量內容。
- 觀察上報與流量計費分開，回執遺失時使用相同觀察 ID 重送。記憶體佇列有上限，滿載或重啟可能遺失部分觀察資料。
- 這些線索只供人工核查，不代表已確認內鬼；尚不提供外層 TLS 指紋或根據觀察自動封禁。

### v0.4.11 更新

- 使用者同步區分空清單與未變更，套用成功後才確認 ETag；部分變更失敗時會繼續重試。
- 上報前先把流量保存為本機批次，支援相容面板的批次去重；收到回覆前斷線或重啟後會重送同一批次。
- 舊面板繼續使用原有接口。若回覆結果不明，相關批次會保留供核對，不會自動重送。
- 併發統計、設備數更新和正常停止時的流量保存已加強。
- 修復 Xray 一般 TLS 憑證熱更新與連線同時讀取時的競態問題。

### v0.4.10 更新

- 同步 gunzi、wyx 兩條上游及其 Xray 核心，納入 Freedom、Windows TUN 和本機傳輸修正。
- 傳統 Shadowsocks AEAD 在同一入站的 TCP、UDP 驗證成功後，共用按金鑰區分的有界 salt 去重記錄。記錄保存在程序記憶體，程序重啟、不同節點與已輪替的舊記錄各有獨立範圍。
- SS2022 UDP 在完整驗證後才保留或刷新會話，同一有效封包只交付一次。每個入站最多保留 65,536 個會話。
- AnyTLS 的短 HTTP 請求改用帳戶前綴索引；認證併發名額可獨立設定。

### v0.4.9 更新

- 同步 gunzi 上游至 `77bd360`，Xray 核心更新至 26.10.31，Go 更新至 1.27.3，預設關閉 MPTCP。
- REALITY 使用上游 `25ea3c0` 的 X25519 相容實作，同時支援傳統及 ML-KEM ClientHello。
- 合併 wyx 上游至 `129abe1`，修正 SS2022 預設使用者金鑰長度與 Freedom 出口的 DNS 策略設定位置。
- 保留 AnyTLS 404、下載反代、UDP 空閒回收、入口多 IP 及 Alpine／資料檔修正。

### 下載線路

- `--proxy` 使用 `https://v4.gh-proxy.org/`；`--direct` 使用 GitHub 直連。也可用 `--proxy=https://proxy.example/` 指定其他 HTTPS 反代前綴。
- 安裝／更新成功後，線路保存至 `/etc/v2node/download-proxy`。反代涵蓋安裝腳本、管理腳本與節點壓縮包。
- 版本查詢使用 GitHub API，解析具體標籤後再下載 `/releases/download/<標籤>/...`，不依賴反代的 `latest/download` 路徑。API 無法連線時，指定版本即可跳過查詢。
- 更新會先完成下載、壓縮包檢查及管理腳本語法檢查，再替換程式；下載或檢查失敗時保留舊程式。

## 常用命令

| 命令 | 用途 |
| --- | --- |
| `v2node` | 開啟管理選單 |
| `v2node status` | 查看服務狀態 |
| `v2node start` / `v2node stop` | 啟動／停止服務 |
| `v2node restart` | 重啟服務 |
| `v2node log` | 查看執行日誌 |
| `v2node version` | 查看已安裝的程式版本 |
| `v2node enable` / `v2node disable` | 啟用／取消開機自啟 |
| `v2node generate` | 重新生成配置 |
| `v2node uninstall` | 卸載節點程式 |

### 配置與檔案

| 路徑 | 用途 |
| --- | --- |
| `/etc/v2node/config.json` | 節點配置，更新時保留 |
| `/usr/local/v2node/v2node` | 節點執行檔 |
| `/usr/local/v2node/geoip.dat`、`geosite.dat` | Xray 預設讀取的資料檔 |
| `/etc/v2node/geoip.dat`、`geosite.dat` | 保留給既有明確指定的資料檔路徑 |
| `/etc/v2node/download-proxy` | 保存的下載線路 |
| `/var/log/v2node.log` | 新版 OpenRC 啟動檔捕捉的標準輸出與錯誤 |
| `/var/lib/v2node/traffic` | Linux 待報流量批次；更新及卸載時保留 |

## 功能說明

### 可靠流量上報

節點先將流量批次寫入磁碟，再向面板上報。支援批次協議的面板會以批次 ID 去重；斷線或回覆遺失時，節點可安全重送相同批次。面板需先安裝相應的資料庫表和處理服務，否則不會啟用此協議。

對舊面板，節點仍使用舊接口，但不自動重送結果不明的請求。這類檔案以 `.unconfirmed.json` 結尾，日誌會顯示所在目錄；請先對照面板入帳紀錄，再決定是否補報。不要直接刪除或重送未核對的批次。

核對舊面板的待處理批次時，先停止節點服務，再使用實際節點 ID 執行：

```bash
/usr/local/v2node/v2node traffic list --node 12
# 已確認面板已入帳：
/usr/local/v2node/v2node traffic resolve --node 12 --batch 批次ID --decision applied --confirm
# 已確認面板沒有入帳，才使用 retry：
/usr/local/v2node/v2node traffic resolve --node 12 --batch 批次ID --decision retry --confirm
```

處理後重新啟動節點。若不同面板使用相同節點 ID，加上 `--api-host` 指定配置中的面板網址；自訂配置路徑可用 `-c` 指定。列表包含使用者 ID 和流量，請在可信環境查看。

Linux 預設目錄為 `/var/lib/v2node/traffic`。可在對應 `Nodes` 項目設定 `"TrafficCacheDir": "/path/to/traffic"`；目錄須可寫入並保留於重啟後。自訂目錄也應避開卸載時會刪除的 `/etc/v2node`。批次按面板網址及節點 ID 分開，變更網址或 ID 前應先檢查舊目錄是否還有待報資料。檔案包含使用者 ID 和流量，請限制存取及妥善備份。

正常停止時會保存尚未上報的計數；突然斷電或強制終止時，最後一次落盤之後仍在記憶體的流量可能遺失。磁碟滿或無法寫入時，節點會記錄錯誤並保留記憶體計數，需盡快修復磁碟問題。

### 測活行為觀察

支援觀察協議的面板可選擇下發開關、指定目標與指紋規則。開啟後，節點將指定目標的帳號 ID、來源 IP、目標、時間及可取得的指紋交由面板合併觀察窗口。未上報名稱的 AnyTLS 客戶端，或完整命中已設定指紋組合的連線，訪問其他目標時亦可記錄不含目標的指紋摘要；同一條外層連線只計一次。內層 JA4 僅從原有嗅探緩衝中的完整 TLS 握手取得，不保存通訊內容；節點不會自行封禁帳號。佇列最多 8192 筆，重啟可能遺失待報資料，滿時會在日誌報告丟棄。

公共測試網站及圖片中的 IP 也可能由正常用戶使用；客戶端提供的目標或嗅探域名不能證明連線成功或目的端真實身分。TLS 指紋不能單獨判定是否為內鬼，AnyTLS 名稱由客戶端自報；名稱摘要也可能透過猜測常見名稱比對。沒有圖中專用回顯地址的可信清單。舊面板沒有開關時不啟用採集；開關改變時依原有機制更新，規則變更則無需重載代理。

### AnyTLS 內建 404

AnyTLS 使用 **TCP + TLS** 時，預設對未通過認證的正常 HTTP/1.0、HTTP/1.1 請求回傳 nginx 樣式的 `404 Not Found`，無需額外部署網站或 Nginx。

- 沿用節點現有證書與面板證書下發，正確密碼繼續使用 AnyTLS 代理流程。
- GET 回傳固定頁面；HEAD 的 `Content-Length` 相同，但沒有頁面內容。回應包含 `Server: nginx`、GMT `Date`、`Content-Type` 和 `Connection: close`。
- 此模式只協商 `http/1.1`，不回顯請求中的路徑、Host 或其他資料。

如需關閉，在對應的 `Nodes` 項目中加入 `"AnyTLSRejectHTTP": false`，保留其他欄位。

<details>
<summary>認證與連線限制</summary>

請求頭上限為 32 KiB，沿用原有認證超時；同時最多處理 128 個認證，回應寫入超時為 2 秒。成功認證後即釋放名額，不限制已建立的代理會話數量。

無法解析的二進位、不完整或超大請求會關閉連線。其他傳輸方式維持原有行為；明確設為 `true` 時，僅接受 AnyTLS + TCP + TLS 配置。

</details>

每個 AnyTLS 入站預設允許 128 條連線同時等待認證。可在 `Nodes` 項目設定 `AnyTLSMaxPendingAuth`（1–65535，0 使用預設值）。關閉 404 後，認證名額仍然生效。合法連線認證完成後會立即釋放名額。

此功能提供固定 HTTP 回應，TLS 握手與異常請求處理仍可能有別於真正 Nginx，也不新增重放防護。

### REALITY 舊客戶端相容

採用 [wyx2685/REALITY 上游實作](https://github.com/wyx2685/REALITY/commit/25ea3c0fa2550b72ee2ba20fd8d70c9a6789b274)，接受有效的傳統 X25519 或混合金鑰 ClientHello，不再強制要求 `X25519MLKEM768`，保留金鑰認證及 VLESS UUID 驗證。

mihomo v1.19.31 使用 `chrome` 指紋時，未設定或已啟用 `support-x25519mlkem768` 的情況均有跨客戶端測試。REALITY 認證失敗仍回落到配置的目標站；REALITY 通過但 VLESS UUID 錯誤時，維持原有拒絕行為。

## 啟動排錯

先查看狀態與日誌：

```bash
v2node status
v2node log
```

### Alpine／OpenRC 顯示 crashed

`crashed` 可能是程序退出，也可能涉及服務狀態，需要依日誌判斷。新版安裝腳本會在下載檢查完成後停止舊程序、替換執行檔並重新啟動，亦可處理舊程序被替換或已退出後留下的狀態。

使用本文開頭的目前安裝腳本重新安裝所需版本，配置會保留。若舊管理腳本提示不支援 Alpine 日誌，先執行 `v2node update_shell`；新版服務啟動檔的日誌也可直接用 `tail -n 100 /var/log/v2node.log` 查看。

### 找不到 geoip.dat／geosite.dat

若日誌出現 `failed to open geoip.dat` 或載入 `geoip:cn` 失敗，請確認資料檔存在於 `/usr/local/v2node`。目前安裝腳本會同時補齊程式目錄與 `/etc/v2node` 的資料檔，重新安裝所需版本即可修復。

<details>
<summary>需要前台查看啟動輸出時</summary>

先停止後台服務，避免重複程序佔用端口：

```bash
v2node stop
cd /usr/local/v2node
./v2node server --config /etc/v2node/config.json
```

完成排查後按 `Ctrl+C` 結束前台程序，再執行 `v2node start` 恢復後台服務。

</details>

## 開發與發佈

### 本地構建與測試

使用 `go.mod` 指定的 Go 版本；目前為 Go 1.27.3、Xray 26.10.31。

```bash
build_version=dev
GOEXPERIMENT=jsonv2 go build -trimpath \
  -ldflags "-X github.com/wyx2685/v2node/cmd.version=$build_version -s -w -buildid=" \
  -o build_assets/v2node .
GOEXPERIMENT=jsonv2 go test ./... github.com/xtls/xray-core/proxy/anytls
python3 -m unittest discover -s tests -v
```

<details>
<summary>mihomo 與 Alpine 整合測試</summary>

mihomo 跨客戶端測試支援 Linux／Windows amd64。以下為 Linux 範例，測試核心下載時會核對固定的 SHA-256：

```bash
python3 tests/fetch_mihomo.py --output .local/test-tools/mihomo
V2NODE_MIHOMO_TEST_BINARY="$PWD/.local/test-tools/mihomo" \
  V2NODE_REQUIRE_MIHOMO_TEST=1 GOEXPERIMENT=jsonv2 \
  go test ./core -run TestMihomoRealityCompatibility -v
```

測試覆蓋預設 ClientHello、ML-KEM、普通 HTTPS 回落、錯誤 REALITY 金鑰與錯誤 VLESS UUID，流量僅在 loopback 轉發。

Alpine 3.21 的服務更新與資料檔載入測試需要 Docker、Go、curl 及 unzip：

```bash
bash tests/test_alpine_openrc.sh
```

GitHub Actions 會強制執行上述整合測試。

</details>

### GitHub Actions 發佈

開啟 **Actions → Build and Release → Run workflow**，選擇 `main` 並填寫 `version`：

| `version` 輸入 | 執行結果 |
| --- | --- |
| 留空 | 測試與構建，產生 Artifacts |
| `v1.2.3` | 全部測試與平台構建成功後，自動建立標籤及正式 Release，設為 Latest |
| `v1.2.3-rc.1` | 發佈為 Pre-release，不設為 Latest |

版本號僅為格式示例。已存在的標籤或 Release 會提前拒絕；附件全部上傳後才公開 Release。上傳失敗留下的草稿，可從該次執行的 **Re-run failed jobs** 繼續處理。

也可手動建立新的 Release，觸發同一流程構建並附加安裝包。

### 上游與核心來源

| 元件 | 本分支使用的來源 |
| --- | --- |
| 節點主程式 | [gunzi-666/v2node `15a5d1e`](https://github.com/gunzi-666/v2node/commit/15a5d1e3e089acd5be124de4cebde7d904b0ae01)，另合併 [wyx2685/v2node `5c2360f`](https://github.com/wyx2685/v2node/commit/5c2360f95db39f61271e701eabdee200ba8075ea) |
| Xray 核心 | [Alma0010/Xray-core `e0205c1c`](https://github.com/Alma0010/Xray-core/tree/e0205c1c42bda7ba283e7a4a0eb74a721f9683d1)，基於 gunzi 的 `8c530a56f572` |
| REALITY | [wyx2685/REALITY `25ea3c0`](https://github.com/wyx2685/REALITY/commit/25ea3c0fa2550b72ee2ba20fd8d70c9a6789b274) |

核心衍生模組的版本固定於 [`go.mod`](go.mod)。
