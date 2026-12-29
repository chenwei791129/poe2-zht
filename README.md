# poe2-zht

讓 macOS 國際版《Path of Exile 2》顯示繁體中文的補丁工具，支援 Steam 版與官網安裝版。單一執行檔，不需安裝其他執行環境，只支援 Apple Silicon。

> **風險聲明**：本工具會修改本機遊戲的資源索引與語言設定，不修改執行檔或原有資源內容，也不繞過反作弊。任何修改仍可能受 Grinding Gear Games 使用條款限制，請自行評估風險。本專案不包含任何遊戲資源或譯文。

## 原理

國際版遊戲已內建官方繁中資源，只是沒有開放選擇。本工具把「日文」的位置換成繁中，再將遊戲語言設為日文：

```text
套用前   日文 ──► 日文資源          套用後   日文 ──┐  日文資源
         繁中 ──► 繁中資源                   繁中 ──┴► 繁中資源
```

- **文字表、圖片、UI 字體設定**：只修改資源索引 `Bundles2/_.index.bin`，將日文項目指向繁中資源。
- **詞綴說明（`.csd`）**：所有語言共用同一檔案，因此將繁中段落寫入日文段落，另存為 `Bundles2/_poe2_zh_hant/patch.bundle.bin`。
- **語言設定**：將 `Preferences/poe2_production_Config.ini` 改為 `language=ja-JP`。

兩個版本的資源格式相同，差別在存放方式：

- **Steam 版**：資源是散檔，直接換掉索引檔並加入疊加封包。
- **官網版**：所有資源都包在 `Content.ggpk`。工具會將新索引與疊加封包寫入檔案內的可用空間，空間不足時則附加到檔尾。最後才把檔頭指向新目錄，不覆蓋原有資源。

套用期間無法使用日文介面。

## 使用方式

從 [Releases](https://github.com/chenwei791129/poe2-zht/releases/latest) 下載 `poe2-zht-darwin-arm64.zip` 並解壓縮。執行檔沒有 Apple 簽章，首次開啟若被 macOS 擋下，請到「系統設定 → 隱私權與安全性」選擇「強制打開」，或執行：

```bash
xattr -d com.apple.quarantine poe2-zht
```

關閉遊戲後開啟互動介面，或在 Finder 雙擊執行檔：

```bash
./poe2-zht
```

也可以直接使用指令：

```bash
./poe2-zht check              # 檢查狀態並預檢，不修改檔案
./poe2-zht apply              # 套用
./poe2-zht play               # 以繁中開啟官網版，需要時先套用
./poe2-zht restore            # 還原
./poe2-zht apply --game-dir "/path/to/Path of Exile 2"
```

若兩個版本都有安裝，除了 `play` 只適用於官網版，其他指令預設會依序處理兩個版本。若只想處理其中一個，請用 `--game-dir` 指定目錄。

每個版本套用約需 20 秒與 3.5 GB 記憶體。執行期間請勿關閉視窗；若中斷後出現鎖檔訊息，確認沒有其他補丁程序後，依訊息刪除鎖檔再重試。

## 開啟遊戲

- **Steam 版**：照平常從 Steam 啟動。
- **官網版**：用互動介面的「以繁中開啟官網版」或 `poe2-zht play`。啟動器會停在 `Connecting...`，直接按 **Launch** 即可。照平常的方式開啟時，啟動器會重新下載原版索引，畫面會變回日文；檔案不會損壞，重新套用就好。

## 遊戲更新後

- **Steam 版**：等更新完成後再套用一次。
- **官網版**：照平常的方式開啟，讓啟動器完成更新後關閉，再套用一次。不必先還原。

還原時會回到套用前的語言；若你在套用後自己改過遊戲語言，則保留你的選擇。

## 還原

還原會恢復原版索引與語言設定，還原所需的資料存在遊戲目錄中：

- **Steam 版**：`.poe2-steam-zh-backup/`，內含原版索引的完整備份。
- **官網版**：`.poe2-zht-backup/`，只有一個小紀錄檔，因為原版資料仍留在 `Content.ggpk` 裡。

若遊戲已更新索引，還原會保留新版，不會以舊備份覆蓋。

## 開發

需要 Go 1.27.5 以上版本，測試只能在 macOS 執行。

```bash
go vet ./... && go test ./...
CGO_ENABLED=0 GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o poe2-zht .
```

合併到 `main` 後，release-please 會依 commit 訊息維護發佈 PR；合併該 PR 就會建立 tag 與 Release，並上傳執行檔。

`internal/patcher/ooz.wasm` 是 [`ooz-wasm` 2.0.0](https://github.com/SnosMe/ooz-wasm) npm 套件 `build/ooz.js` 內嵌的 WebAssembly 模組，未經修改，SHA-256 為 `be3ceea0fc7b4a9ea24715781ea55de9645964a8f2347a1b06c0c859a2eb4bcd`。對應的原始碼與建置設定在 [`SnosMe/ooz-wasm@ebed828`](https://github.com/SnosMe/ooz-wasm/tree/ebed82851988add824e092dc4db320c8fa39aaca)。

## 授權與致謝

採用 GPL-3.0-or-later，詳見 [`LICENSE`](LICENSE)。

- 原始 Node.js 版本：[`nikai/poe2-steam-macos-zh-helper`](https://github.com/nikai/poe2-steam-macos-zh-helper)（GPL-3.0-or-later）
- Oodle 解壓縮：[`ooz-wasm`](https://github.com/SnosMe/ooz-wasm)（GPL-3.0-or-later）
- 語系映射與 `.csd` 改寫：[`ppp753951555/poe2-mac-zh-hant`](https://github.com/ppp753951555/poe2-mac-zh-hant)
- 疊加封包：[`unicon221/POE_patch_CHT`](https://github.com/unicon221/POE_patch_CHT) 與 `LibGGPK3`
