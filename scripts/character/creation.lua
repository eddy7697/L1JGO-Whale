-- Character creation data tables
-- ClassType: 0=Prince, 1=Knight, 2=Elf, 3=Wizard, 4=DarkElf, 5=DragonKnight, 6=Illusionist

CLASS_DATA = {
    [0] = { str=13, dex=10, con=10, wis=11, cha=13, intel=10, bonus=8,
            base_hp=14, base_mp=2, mp12=3, mp16=4, male_gfx=0,    female_gfx=1 },
    [1] = { str=16, dex=12, con=14, wis=9,  cha=12, intel=8,  bonus=4,
            base_hp=16, base_mp=1, mp12=2, male_gfx=61,   female_gfx=48 },
    [2] = { str=11, dex=12, con=12, wis=12, cha=9,  intel=12, bonus=7,
            base_hp=15, base_mp=4, mp16=6, male_gfx=138,  female_gfx=37 },
    [3] = { str=8,  dex=7,  con=12, wis=12, cha=8,  intel=12, bonus=16,
            base_hp=12, base_mp=6, mp16=8, male_gfx=734,  female_gfx=1186 },
    [4] = { str=12, dex=15, con=8,  wis=10, cha=9,  intel=11, bonus=10,
            base_hp=12, base_mp=3, mp12=4, mp16=6, male_gfx=2786, female_gfx=2796 },
    [5] = { str=13, dex=11, con=14, wis=12, cha=8,  intel=11, bonus=6,
            base_hp=16, base_mp=2, male_gfx=6658, female_gfx=6661 },
    [6] = { str=11, dex=10, con=12, wis=12, cha=8,  intel=12, bonus=10,
            base_hp=14, base_mp=5, mp16=6, male_gfx=6671, female_gfx=6650 },
}

-- Initial spells per class (only Wizard gets starting spells)
CLASS_SPELLS = {
    [3] = {4},  -- C_CreateChar.initNewChar persists only Energy Bolt.
}

function get_char_create_data(class_type)
    local d = CLASS_DATA[class_type]
    if not d then return nil end

    local result = {}
    for k, v in pairs(d) do
        result[k] = v
    end

    result.initial_spells = CLASS_SPELLS[class_type] or {}
    return result
end

-- Eddy CalcInitHpMp: CON affects later growth, not starting HP.
function calc_init_hp(class_type, con)
    local d = CLASS_DATA[class_type]
    return d and d.base_hp or 1
end

function calc_init_mp(class_type, wis)
    local d = CLASS_DATA[class_type]
    if not d then return 1 end
    -- Java falls back to each class's default outside its explicit switch cases.
    if wis >= 16 and wis <= 18 then
        return d.mp16 or d.base_mp
    elseif wis >= 12 and wis <= (class_type == 1 and 13 or 15) then
        return d.mp12 or d.base_mp
    end
    return d.base_mp
end
