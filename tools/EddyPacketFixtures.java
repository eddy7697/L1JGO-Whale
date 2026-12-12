import java.util.HexFormat;
import l1j.server.Config;
import l1j.server.server.serverpackets.*;

// Offline only. No Config.load(), GameServer.getInstance(), or database access.
// From this repository's bin directory, run with JDK 25:
// java -cp /path/to/L1JServer.jar ../tools/EddyPacketFixtures.java
class EddyPacketFixtures {
    private static void emit(String name, ServerBasePacket packet) throws Exception {
        System.out.println(name + " " + HexFormat.of().formatHex(packet.getContent()));
    }

    public static void main(String[] args) throws Exception {
        Config.CLIENT_LANGUAGE_CODE = "BIG5";
        Config.ENABLE_HP_MP_32BIT = true;
        Config.MAX_HP_MP_VALUE = 2_000_000_000;
        emit("buff", new S_BuffIconByGfx(321, 9218));
        emit("buff_clear", new S_BuffIconByGfx(-1, 9218));
        emit("buff_cap", new S_BuffIconByGfx(40000, 9218));
        emit("delay", new S_SkillDelay(321, 123456));
        emit("learn_1", new S_AddSkill(0, 8));
        emit("learn_5", new S_AddSkill(4, 64));
        emit("learn_9", new S_AddSkill(8, 128));
        emit("login_9", new S_AddSkill(0, 0, 0, 0, 0, 0, 0, 0, 128, 0, 0, 0, 0, 0,
                                       0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0));
        emit("speed", new S_SkillHaste(1234567, 1, 720));
        emit("brave", new S_SkillBrave(1234567, 3, 720));
        emit("effect", new S_SkillSound(1234567, 9218));
        emit("weather", new S_Weather(16));
        emit("hp", new S_HPUpdate(80000, 90000));
        emit("hp_zero", new S_HPUpdate(0, 90000));
        emit("mp", new S_MPUpdate(70000, 81000));
        emit("reset", new S_CharReset(7));
        emit("invite", new S_Message_YN(953, "Test"));
        emit("duel", new S_Message_YN(630, "Test"));
    }
}
