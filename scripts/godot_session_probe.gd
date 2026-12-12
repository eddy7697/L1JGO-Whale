extends SceneTree
## Run only via testbot_load.ps1 against its two disposable characters.
var port: int
var password: String
var slots: int

func _initialize() -> void:
	var args := OS.get_cmdline_user_args()
	port = int(args[args.find("--port")+1])
	password = args[args.find("--password")+1]
	slots = int(args[args.find("--slots")+1])
	var ok := run_probe()
	quit(0 if ok else 1)

func login(account: String) -> NetClient:
	var net := NetClient.new()
	net.set_protocol(1)
	net.set_auto_select_first(true)
	if not net.connect_to_server("127.0.0.1",port,account,password):
		return null
	var limit := Time.get_ticks_msec()+15000
	while Time.get_ticks_msec()<limit:
		net.poll()
		if net.has_connection_error() or net.get_stage()==6:
			print("FAIL: connection ",account," ",net.get_connection_error()," reject ",net.get_reject_reason())
			return null
		if net.is_in_world(): return net
		OS.delay_msec(16)
	print("FAIL: login timed out ",account," stage ",net.get_stage())
	return null

func pump(clients: Array, ms: int) -> void:
	var limit := Time.get_ticks_msec()+ms
	while Time.get_ticks_msec()<limit:
		for client in clients: client.poll()
		OS.delay_msec(16)

func run_probe() -> bool:
	var a := login("load000")
	if not a:
		print("FAIL: inventory login")
		return false
	pump([a],400)
	var ids := inventory_ids(a)
	if ids.size() != slots: return false
	ids.reverse()
	if not a.send_inventory_order(ids): return false
	pump([a],400)
	a.disconnect_from_server()
	OS.delay_msec(1200)
	a = login("load000")
	if not a: return false
	pump([a],400)
	var saved := inventory_ids(a)
	if ids != saved:
		print("FAIL: inventory after relog ",saved)
		return false
	print("PASS: inventory contents and order after relog")
	var b := login("load001")
	if not b: return false
	var clients := [a,b]
	pump(clients,500)
	for accept in [false,true]:
		if not a.party_invite(b.get_player_id()): return false
		pump(clients,500)
		var prompts := b.take_questions()
		if prompts.size()!=1 or int(prompts[0].type) not in [953,954]:
			print("FAIL: party prompt ",prompts)
			return false
		var q: Dictionary = prompts[0]
		if not b.answer(q.type,q.seq,accept): return false
		pump(clients,900)
		for client in clients:
			var party: Dictionary = client.get_own_char().get("party",{})
			var count: int = party.get("members",[]).size()
			if count != (2 if accept else 0):
				print("FAIL: party answer ",accept," sequence ",q.seq," member count ",count)
				return false
	print("PASS: party rejection and acceptance")
	# Compare actual decoded messages on the receiving client.
	for message in ["附近測試", "#隊伍測試"]:
		if not a.say(message): return false
		pump(clients,650)
		var is_party: bool = message.begins_with("#")
		var expected := "(load000) 隊伍測試" if is_party else "load000: 附近測試"
		if not received(b,11 if is_party else 0,expected):
			print("FAIL: message not received ",message)
			return false
	if not b.whisper("load000","密語測試"): return false
	pump(clients,650)
	if not received(a,1,"load001: 密語測試"):
		print("FAIL: no whisper")
		return false
	print("PASS: local, party and whisper chat")
	if not a.request_pledge_ext(): return false
	pump(clients,1200)
	var result: Dictionary = a.get_own_char().get("pledge_result",{})
	if int(result.get("action",0)) == 1 and int(result.get("code",0)) == 11:
		print("PASS: clanless pledge info returns 11")
	else:
		print("DIFF: clanless pledge info expected code 11, got ",result)
	b.party_leave()
	pump(clients,250)
	for client in clients: client.disconnect_from_server()
	pump(clients,250)
	return true

func inventory_ids(client: NetClient) -> PackedInt64Array:
	var ids := PackedInt64Array()
	for item in client.get_inventory():
		var index := int(item.object_id)-1000000
		var qty := 1000000 if index==0 else (100 if index==1 else 1)
		if index < 0 or index >= slots or ids.has(item.object_id) or int(item.count)!=qty or str(item.name_key).is_empty():
			print("FAIL: inconsistent decoded inventory entry ", item)
			return PackedInt64Array()
		ids.append(item.object_id)
	return ids

func received(client: NetClient, channel: int, expected: String) -> bool:
	for message in client.take_messages():
		if int(message.get("type",-1)) == channel and str(message.get("text","")) == expected:
			print("CHAT ",message.get("type")," ",message.get("text"))
			return true
	return false
