# Godot 封包入口對照

依 Eddy 的 PacketHandler、Godot 的 messages.hpp 與 Go 的 context.go 比對。只計一個位元組可達的編號。編號相同仍可能有格式、子動作、狀態限制或玩法差異。

## 客戶端送往伺服器

Eddy 有 90 個分派編號。Go 未註冊的編號共 3 個（173, 185, 241）。Godot 宣告且 Eddy 有分派的編號共 53 個，其中 1 個未在 Go 註冊。

實測條件和版本見 [Godot 驗收紀錄](EDDY_GODOT.md)。未雙端驗證代表尚無本輪兩端相同劇本的結果。

| 編號 | Godot 訊息宣告 | Eddy 分派 | Go 入口 | 本輪檢查範圍 |
|---:|---|---|---|---|
| 2 | Trade | C_Trade | HandleAskTrade | 未雙端驗證 |
| 3 | BookmarkDelete | C_DeleteBookmark | HandleDeleteBookmark | 未雙端驗證 |
| 4 | BuddyList | C_Buddy | HandleQueryBuddy | 未雙端驗證 |
| 5 | — | C_Fight | HandleDuel | — |
| 6 | UseSkill | C_UseSkill | HandleUseSpell | 雙端收到 500 ms 冷卻，10 ms 技能可再送 |
| 7 | ChangeChar | C_NewCharSelect | HandleChangeChar | 未雙端驗證 |
| 10 | — | C_Board | HandleBoardOrPlate | — |
| 11 | Amount | C_Amount | HandleHypertextInputResult | 未雙端驗證 |
| 13 | — | C_WarePassword | HandleWarehousePassword | — |
| 14 | ClientVersion | C_ServerVersion | HandleVersion | 雙端版本握手進入選角 |
| 18 | EmblemUpload | C_EmblemUpload | HandleEmblemUpload | 未雙端驗證 |
| 19 | — | C_TaxRate | HandleTaxRate | — |
| 20 | — | C_SelectList | HandleSelectList | — |
| 25 | DropItem | C_DropItem | HandleDropItem | 未雙端驗證 |
| 26 | LoginToServerOk | C_LoginToServerOK | HandleChatOptions | Go 有頻道開關測試，未比對所有預設組合 |
| 29 | MoveChar | C_MoveChar | HandleMove | 未雙端驗證 |
| 33 | LeaveParty | C_LeaveParty | HandleLeaveParty | 雙端送出離隊，未核對解散後狀態 |
| 34 | NpcTalk | C_NPCTalk | HandleNpcTalk | 交談距離與例外須對照 |
| 37 | — | C_TradeAddItem | HandleAddTrade | — |
| 38 | — | C_Shop | HandleShop | — |
| 39 | SkillBuy | C_SkillBuy | HandleBuySpell | 未雙端驗證 |
| 40 | — | C_Chat | HandleChat | — |
| 41 | Door | C_Door | HandleOpen | 未雙端驗證 |
| 43 | PartyList | C_Party | HandleWhoParty | 未雙端驗證 |
| 44 | — | C_Drawal | HandleCastleWithdraw | — |
| 45 | GiveItem | C_GiveItem | HandleGiveItem | 未雙端驗證 |
| 47 | — | C_ShopList | HandleQueryPrivateShop | — |
| 50 | — | C_Propose | HandleMarriage | — |
| 51 | CheckPk | C_CheckPK | HandleCheckPK | 未雙端驗證 |
| 52 | — | C_Teleport | HandleTeleport | — |
| 56 | — | C_Deposit | HandleCastleDeposit | — |
| 61 | LeaveClan | C_LeaveClan | HandleLeaveClan | 未雙端驗證 |
| 62 | — | C_FishClick | HandleFishClick | — |
| 63 | — | C_RestartMenu | HandleRankControl | — |
| 68 | Pledge | C_Pledge | HandleWhoPledge | 未雙端驗證 |
| 69 | BanClan | C_BanClan | HandleBanMember | 未雙端驗證 |
| 71 | — | C_TradeOK | HandleAcceptTrade | — |
| 72 | EmblemDownload | C_EmblemDownload | HandleEmblemDownload | 未雙端驗證 |
| 76 | — | C_PledgeRecommendation | HandleClanMatching | — |
| 78 | PledgeContent | C_PledgeContent | HandlePledgeWatch | 未雙端驗證 |
| 84 | NewChar | C_CreateChar | HandleCreateChar | Go 七職測試，未跑雙端建角 UI |
| 86 | — | C_TradeCancel | HandleCancelTrade | — |
| 87 | — | C_Mail | HandleMail | — |
| 90 | Title | C_Title | HandleTitle | 未雙端驗證 |
| 95 | — | C_KeepALIVE | sendGameTime | — |
| 98 | — | C_CharReset | HandleCharReset | — |
| 103 | — | C_PetMenu | HandlePetMenu | — |
| 112 | PickUpItem | C_PickUpItem | HandlePickupItem | 未雙端驗證 |
| 114 | — | C_BoardRead | HandleBoardRead | — |
| 118 | — | C_FixWeaponList | HandleFixWeaponList | — |
| 119 | LoginPacket | C_AuthLogin | HandleAuthDirect | 雙端測試帳號登入 |
| 120 | — | C_ExtraCommand | HandleAction | — |
| 121 | Attr | C_Attr | HandleAttr | 雙端組隊接受與拒絕，聯盟 223 尚未處理 |
| 122 | — | 無動作 | HandleQuit | — |
| 123 | — | C_Attack | HandleFarAttack | — |
| 125 | NpcAction | C_NPCAction | HandleNpcAction | 進階變身選單命令有差異 |
| 136 | Chat | C_Chat | HandleSay | 雙端一般和組隊聊天，聯合血盟頻道有差異 |
| 137 | LoginToServer | C_LoginToServer | HandleEnterWorld | 雙端進入地圖 4 |
| 138 | DeleteInventoryItem | C_DeleteInventoryItem | HandleDestroyItem | 未雙端驗證 |
| 141 | — | C_BoardWrite | HandleBoardWrite | — |
| 145 | SkillBuyOK | C_SkillBuyOK | HandleBuyableSpell | 未雙端驗證 |
| 153 | — | C_BoardDelete | HandleBoardDelete | — |
| 161 | Result | C_Result | HandleBuySell | 商店與倉庫有 Go 測試，未跑雙端交易 |
| 162 | DeleteChar | C_DeleteChar | HandleDeleteChar | 未雙端驗證 |
| 164 | UseItem | C_ItemUSe | HandleUseItem | 四個物品 ID 類別衝突 |
| 165 | Bookmark | C_AddBookmark | HandleBookmark | 未雙端驗證 |
| 171 | Exclude | C_Exclude | HandleExclude | 未雙端驗證 |
| 173 | — | C_ExitGhost | **未註冊** | — |
| 177 | Restart | C_Restart | HandleRestart | 未雙端驗證 |
| 184 | ChatWhisper | C_ChatWhisper | HandleWhisper | 雙端收到繁中密語 |
| 185 | — | C_CallPlayer | **未註冊** | — |
| 194 | JoinClan | C_JoinClan | HandleJoinClan | 未雙端驗證 |
| 199 | — | C_ChatParty | HandlePartyControl | — |
| 202 | DelBuddy | C_DelBuddy | HandleRemoveBuddy | 未雙端驗證 |
| 206 | Who | C_Who | HandleWho | 指定角色查詢回覆有差異 |
| 207 | AddBuddy | C_AddBuddy | HandleAddBuddy | 未雙端驗證 |
| 210 | — | C_AuthLogin | HandleAuthBeanFun | — |
| 219 | EnterPortal | C_EnterPortal | HandleEnterPortal | 未雙端驗證 |
| 222 | CreateClan | C_CreateClan | HandleCreateClan | 未雙端驗證 |
| 223 | — | C_SelectTarget | HandleSelectTarget | — |
| 225 | ChangeHeading | C_ChangeHeading | HandleChangeDirection | 未雙端驗證 |
| 227 | War | C_War | HandleWar | 未雙端驗證 |
| 229 | Attack | C_Attack | HandleAttack | 未雙端驗證 |
| 230 | CreateParty | C_CreateParty | HandleInviteParty | 雙端組隊邀請 |
| 231 | — | C_Ship | HandleEnterShip | — |
| 240 | InventoryOrder | C_InventoryOrder | HandleInventoryOrder | 雙端重登保留排序，落盤時機不同 |
| 241 | PledgeExt | C_PledgeExt | **未註冊** | 雙端不同，無血盟查詢僅 Eddy 回傳 11 |
| 244 | — | C_CharcterConfig | HandleCharConfig | — |
| 254 | — | C_SendLocation | HandleWindows | — |
| 255 | BanParty | C_BanParty | HandleBanishParty | 未雙端驗證 |

## 伺服器回覆

Godot 宣告 66 個 S 編號。以下列出 Go 常數表找不到同值者。直接寫入數字或另處定義的封包仍須檢查發送點，不能據此判定功能缺少。

- 155 OwnCharStatus2
