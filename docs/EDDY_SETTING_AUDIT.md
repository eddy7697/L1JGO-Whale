# Eddy 參數對照

讀取 Config.java 的環境變數映射及六份 properties。只列出遊戲參數的數字、布林或時長。本機 .env 優先於 properties，未查詢執行中 JVM。Go 兩欄依序為 server.toml 和 server.godot.toml 的明列值，強化欄已換算為百分數。讀入鍵名不代表遊戲行為相同。

| 參數 | properties | 含本機 .env | Go 預設範本 | Godot 比對範本 |
|---|---:|---:|---:|---:|
| RateXp | 100.0 | 32767.0 | 1 | 100 |
| RateLawful | 100.0 | 100.0 | 1.0 | 100.0 |
| RateKarma | 100.0 | 100.0 | — | 100.0 |
| RateDropAdena | 10.0 | 100.0 | 1 | 10 |
| RateDropItems | 1.0 | 2.0 | 1 | 1 |
| RateWeightLimit | 10.0 | 10.0 | 1.0 | 10.0 |
| RateShopSellingPrice | 1.0 | 1.0 | — | 1.0 |
| RateShopPurchasingPrice | 1.0 | 1.0 | — | 1.0 |
| EnchantChanceWeapon | 10 | 100 | 10.0 | 10.0 |
| EnchantChanceArmor | 10 | 100 | 10.0 | 10.0 |
| AttrEnchantChance | 10 | 100 | 10.0 | 10.0 |
| GlobalChatLevel | 1 | 30 | — | 1 |
| WhisperChatLevel | 1 | 1 | — | 1 |
| AutoLoot | 2 | 2 | — | — |
| LootingRange | 15 | 50 | — | — |
| ElixirStatCap | 35 | 50 | — | — |
| ElixirMaxUses | 5 | 50 | — | — |
| ChangeTitleByOneself | true | false | true | true |
| DefaultCharacterSlot | 8 | 8 | 6 | 8 |
| MaxPersonalWarehouseItem | 150 | 100 | — | — |
| GodotBuffIconPacket | false | false | — | true |
| GodotSkillDelayPacket | false | false | — | true |
| GodotItemDescNoGfxFallback | false | false | — | true |
| GodotShopBlessPrefix | false | false | — | true |
| MaximumOnlineUsers | 30 | 30 | 30 | 30 |
| AutoCreateAccounts | true | true | true | true |
| DeleteCharacterAfter7Days | true | true | true | true |
| HouseTaxInterval | 10 | 10 | 10 | 10 |
| WarTime | 2h | 2h | 2h | 2h |
| WarInterval | 4d | 4d | 96h | 96h |
| NonPvP | true | true | — | — |
| NoviceProtectionIsActive | true | false | — | — |
| MaxHpMpValue | 2000000000 | 2000000000 | — | — |
| EnableHpMp32bit | true | true | — | — |
| MaxPersonalInventoryItem | 255 | 255 | — | — |
| MaxClanWarehouseItem | 200 | 200 | — | — |
| MaxPT | 8 | 8 | — | — |
| MaxChatPT | 8 | 8 | — | — |
| MaxClanMember | 0 | 0 | — | — |
| PrinceMaxHP | 2800 | 32767 | — | 2800 |
| PrinceMaxMP | 1000 | 32767 | — | 1000 |
| KnightMaxHP | 3200 | 32767 | — | 3200 |
| KnightMaxMP | 800 | 32767 | — | 800 |
| ElfMaxHP | 2400 | 32767 | — | 2400 |
| ElfMaxMP | 1600 | 32767 | — | 1600 |
| WizardMaxHP | 2000 | 32767 | — | 2000 |
| WizardMaxMP | 2400 | 32767 | — | 2400 |
| DarkelfMaxHP | 2400 | 32767 | — | 2400 |
| DarkelfMaxMP | 1200 | 32767 | — | 1200 |
| DragonKnightMaxHP | 2600 | 32767 | — | 2600 |
| DragonKnightMaxMP | 1200 | 32767 | — | 1200 |
| IllusionistMaxHP | 2200 | 32767 | — | 2200 |
| IllusionistMaxMP | 2200 | 32767 | — | 2200 |
| Lv50Exp | 1 | 1 | — | — |
| Lv51Exp | 1 | 1 | — | — |
| Lv52Exp | 1 | 1 | — | — |
| Lv53Exp | 1 | 1 | — | — |
| Lv54Exp | 1 | 1 | — | — |
| Lv55Exp | 1 | 1 | — | — |
| Lv56Exp | 1 | 1 | — | — |
| Lv57Exp | 1 | 1 | — | — |
| Lv58Exp | 1 | 1 | — | — |
| Lv59Exp | 1 | 1 | — | — |
| Lv60Exp | 1 | 1 | — | — |
| Lv61Exp | 1 | 1 | — | — |
| Lv62Exp | 1 | 1 | — | — |
| Lv63Exp | 1 | 1 | — | — |
| Lv64Exp | 1 | 1 | — | — |
| Lv65Exp | 2 | 2 | — | — |
| Lv66Exp | 2 | 2 | — | — |
| Lv67Exp | 2 | 2 | — | — |
| Lv68Exp | 2 | 2 | — | — |
| Lv69Exp | 2 | 2 | — | — |
| Lv70Exp | 4 | 4 | — | — |
| Lv71Exp | 4 | 4 | — | — |
| Lv72Exp | 4 | 4 | — | — |
| Lv73Exp | 4 | 4 | — | — |
| Lv74Exp | 4 | 4 | — | — |
| Lv75Exp | 8 | 8 | — | — |
| Lv76Exp | 8 | 8 | — | — |
| Lv77Exp | 8 | 8 | — | — |
| Lv78Exp | 8 | 8 | — | — |
| Lv79Exp | 16 | 16 | — | — |
| Lv80Exp | 32 | 32 | — | — |
| Lv81Exp | 64 | 64 | — | — |
| Lv82Exp | 128 | 128 | — | — |
| Lv83Exp | 256 | 256 | — | — |
| Lv84Exp | 512 | 512 | — | — |
| Lv85Exp | 1024 | 1024 | — | — |
| Lv86Exp | 2048 | 2048 | — | — |
| Lv87Exp | 4096 | 4096 | — | — |
| Lv88Exp | 8192 | 8192 | — | — |
| Lv89Exp | 16384 | 16384 | — | — |
| Lv90Exp | 32768 | 32768 | — | — |
| Lv91Exp | 65536 | 65536 | — | — |
| Lv92Exp | 131072 | 131072 | — | — |
| Lv93Exp | 262144 | 262144 | — | — |
| Lv94Exp | 524288 | 524288 | — | — |
| Lv95Exp | 1048576 | 1048576 | — | — |
| Lv96Exp | 2097152 | 2097152 | — | — |
| Lv97Exp | 4194304 | 4194304 | — | — |
| Lv98Exp | 8388608 | 8388608 | — | — |
| Lv99Exp | 16777216 | 16777216 | — | — |

## 設定轉接範圍

按六份檔案中的有效賦值鍵名盤點。未轉接的鍵可能有其他 Go 設定、固定值、與 Java 執行環境相關，或尚未實作。這裡不把鍵數當成完成率。未列 log.properties 與資料庫連線池 XML。

| 設定檔 | 鍵數 | 可由轉接器讀入 | 未轉接鍵名 |
|---|---:|---:|---|
| rates | 22 | 11 | CreateChanceAncientAmulet、CreateChanceDantes、CreateChanceDiary、CreateChanceHistory、CreateChanceMysterious、CreateChanceProcessing、CreateChanceProcessingDiamond、CreateChanceRecollection、MagicStoneAttr、MagicStoneLevel、RateWeightLimitforPet |
| altsettings | 57 | 12 | AttackMessageOn、AutoLoot、ClanAlliance、ElementalStoneAmount、ElixirMaxUses、ElixirStatCap、EnableHpMp32bit、EnableRangeDamagePacket、ExtraEquipSlots、GDropItemTime、GMshop、GMshopMaxID、GMshopMinID、GetBack、HalloweenIvent、InitBossSpawn、ItemDeletionRange、ItemDeletionTime、ItemDeletionType、ItemExpireAllowTrade、JpPrivileged、LootingRange、MapArrowEdge、MapEdgeWalk、MaxChatPT、MaxClanMember、MaxClanWarehouseItem、MaxDollCount、MaxHpMpValue、MaxNpcItem、MaxPT、MaxPersonalInventoryItem、MaxPersonalWarehouseItem、NonPvP、NpcDeletionTime、ReturnToNature、RevivalPotion、ShowDamageGfx、SimWarPenalty、SpawnHomePoint、SpawnHomePointCount、SpawnHomePointDelay、SpawnHomePointRange、TalkingScrollQuest、WhoCommand |
| charsettings | 64 | 64 | — |
| fights | 4 | 0 | FightIsActive、NoviceMaxLevel、NoviceProtectionIsActive、ProtectionLevelRange |
| record | 14 | 0 | LoggingArmorEnchant、LoggingChatChatParty、LoggingChatClan、LoggingChatCombined、LoggingChatNormal、LoggingChatParty、LoggingChatShout、LoggingChatWhisper、LoggingChatWorld、LoggingWeaponEnchant、writeDeleteItemLog、writeDropLog、writeRobotsLog、writeTradeLog |
| server | 38 | 2 | Allow2PC、AnnounceTimeDisplay、AnnouncementsCycleTime、AutoCreateAccountsPerIpHourly、AutomaticKick、AutosaveInterval、AutosaveIntervalOfInventory、CacheMapFiles、CharacterConfigInServerSide、CheckAttackInterval、CheckMoveInterval、CheckSpellInterval、CheckStrictness、ClientLanguage、CmdActive、Driver、EnableDatabaseResourceLeaksDetection、GameserverHostname、GameserverPort、GeneralSchedulerPoolSize、GeneralThreadPoolSize、GeneralThreadPoolType、HostnameLookups、InjusticeCount、JusticeCount、LevelDownRange、Login、NpcAIImplType、PacketHexDump、Password、PcRecognizeRange、Punishment、SendPacketBeforeTeleport、SkillTimerImplType、TimeZone、URL |
