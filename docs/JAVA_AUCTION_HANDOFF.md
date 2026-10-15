# Java audit 1-24：盟屋拍賣結算

日期：2026-10-15。基準：`f95af7d`（已同步 origin/master）。實作於 `codex/java-audit-auction`，Java 權威為 `E:/L1JTW-Eddy`。

## 對照與實作

- `AuctionTimeController.java:58-142`：每分鐘檢查，嚴格晚於截止時間才結算。原屋主與得標者均存在時給原屋主成交價的 90%（整數捨去），送 527（退款額）與 524（成交價、得標者名）；無原屋主只送 524；有原屋主而流標送 528。兩者皆無時，自目前時間加五個日曆日，保留小時、清除分秒。
- `AuctionTimeController.java:151-199`：按盟主角色 ID 找血盟，與盟主是否在線無關；清除舊屋主血盟的 houseId，保存新血盟 houseId；結標／取消時取消 onSale，稅期設成目前加 `HOUSE_TAX_INTERVAL` 天。Eddy `altsettings.properties:115` 預設為 10。
- Go 新增 `[gameplay] house_tax_interval_days`，缺省或非正值回退 10。Go 已用 `auction_board` 存在與否表示出售狀態，`HouseRepo.LoadAll` 的 `OnSale` 由該表推導，不再增加易失同步的欄位。本批沒有新 migration。
- 結標交易鎖定並核對公告快照，同步保存退款、血盟所有權、稅期與公告移除。成功後才更新線上記憶體及送訊息。離線金幣寫入真正的 `character_items` 物品 40308，修正原本更新不存在的 `characters.adena`。線上金幣以遊戲迴圈快照保存，避免使用尚未自動存檔的舊 DB 數量；原背包沒有金幣時也會建立物品。
- 同路徑的出價原先先退款再更新公告，失敗重試會重複退款。已改成新出價、扣款、前一競標者退款同一交易；回應時重驗盟主、職業、等級、房屋與重複競標資格，拒絕過期／低價／超上限出價。對照 `C_Amount.java:69-106`，525 參數改為退回的金幣數量，移除原本錯送的 526 成功訊息。
- 金幣超過 Go int32 容量或得標者已無對應血盟時，記錄錯誤並保留拍賣等待修復；不照抄 Java 可能溢位、付錢卻遺失所有權的行為。

## 驗證

- `internal/system/auction_parity_test.go`：四種分支、分鐘排程、嚴格到期邊界、預設／自訂稅期、訊息參數、空背包退款、失敗不改記憶體、重試不重複退款、金幣上限、逾期出價與資格重驗。
- `scripts/test_java_auction.ps1`：臨時 PostgreSQL 15 容器與獨立 schema，驗證線上／離線金幣、所有權、onSale、稅期、流標延期、重複請求拒絕、強制中途失敗整筆回復，以及出價扣款／退款原子性。測試結束清理容器，不接觸現有遊戲資料庫。
- 客戶端訊息、佈告欄刷新、房屋使用權與重登／重啟驗收另列 `JAVA_PARITY_LIVE_CHECKLIST.md` V-17。

## 保留範圍

Claude 對 `0272900` 的唯讀交叉審查未發現錯帳或重複發錢缺陷。保留兩個限制：異常得標者／金幣容量會讓公告持續等待修復，目前沒有專用管理員復原指令；低於現價（或已有得標者時等於現價）的出價靜默拒絕。異常結算不能只靠等待自行修復，也不能手動重複發錢；需先釐清血盟或金幣資料再恢復結算。

2-7 未在第三批實作，已於下述第六批補齊。客戶端驗證尚未執行；未推送、未部署或重啟現有伺服器。

## 第六批補充：2-7 盟屋稅（2026-10-15）

本輪先成功 fetch origin/master；本機 master `be84556` 包含遠端 `f95af7d`，領先 19 個提交，以本機 master 為基準。Codex 使用 `codex/java-house-tax`，既有右側 Claude Code session 使用 `codex/java-house-tax-npc`，各自獨立工作樹。

- `HouseTaxTimeController.java`：開服第一次 tick 檢查，其後每十分鐘檢查；只有未出售且嚴格早於現在的稅期才收回。刊登無原屋主、無競標者、底價十萬的公告，截止為現在加五個日曆日、清除分秒；稅期為該截止再加設定天數。全部持有該屋的血盟 houseId 歸零。
- Java 實際呼叫 `setPurchaseBasement(true)`，本輪照原碼設為 true，沒有依旁邊矛盾的日文註解改成 false。收回不額外驅逐、不主動通知。未有人持有但過期的屋也會進入公售。
- `C_NPCAction.java` 的 `payFee`：任何持有該屋的盟員都可繳，無盟主限制。剩餘整天數向零截斷，若 >= `HOUSE_TAX_INTERVAL / 2`（整數除法）直接成功、不扣款、不延期；否則需要 2000 金幣，從**原期限**加設定天數並清除分秒。原屋主仍持有時不因主動出售或已過期而禁止付款；收回後無所有權才拒絕。
- `pay` 送 `agpay` 五參數；非所有者為管家名、2000、1、1、00。成功付款或免繳送 `agpayfee` 兩參數；金幣不足送 189。`payfee` 失敗與 `expel` 送空 htmlID 關窗；`rem` 原碼分支為空，沒有家具移除或回應。
- `expelOtherClan` 依管家找屋，將屋內及地下室中 ClanID 不同者傳往該屋 tel0。保留 Java 沒有施令者身分檢查／GM 例外的行為；ClanID 0 與 0 視為相同。
- Go 付款交易鎖定血盟／房屋、重驗所有權與期限快照，一起保存線上金幣快照與新期限。收回交易一起新增公告、更新稅期／地下室及清除所有血盟持有權；不使用會覆蓋已有競價的 upsert。兩者只在 commit 成功後更新記憶體。DB 失敗不扣款、不清所有權、不刊登快取，控制器下一輪重試。
- 使用既有 `[gameplay] house_tax_interval_days`（預設／非正值回退 10），盟屋稅日期與對話明確採 Eddy `server.properties` 的 Asia/Taipei（UTC+8），不依賴主機或容器時區。交易／控制器在單一遊戲迴圈執行，不支援多個遊戲程序共享同一份在線玩家狀態；管理員直接改 DB 後應重啟載入，不能期待所有在線快取即時同步。

伺服器回歸在 `internal/system/house_tax_test.go`、`internal/handler/house_tax_test.go`，PostgreSQL 回歸在 `internal/persist/house_tax_test.go`。`scripts/test_java_house_tax.ps1` 同時重跑既有拍賣交易，使用隨機臨時容器與 schema，不接現有遊戲 DB。實機驗收見 V-21；部署時需注意開服即會檢查既有過期屋，應先於測試環境確認資料與時區。

程式提交 `3e9db65`，已包含 Claude 管家 `9ab6986` 與關窗修正 `a9f57c3`。最終 build、vet、全套 Go 測試（system 96.425 秒）、diff 檢查及隔離 PostgreSQL 的十五組案例通過；Claude 交叉審查未發現漏帳／重複扣款缺陷。並行寫入限制已註明，現行遊戲迴圈序列化各項房屋操作。
