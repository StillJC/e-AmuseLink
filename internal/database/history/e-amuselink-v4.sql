-- e-AmuseLink schema version 4, as created by S4.5: the seven services/*/sql/schema.sql files, joined in name
-- order. Frozen: migrationV4 must turn the version 3 snapshot into exactly this schema, whatever later versions do.
-- Song and course catalog: factual names for the numbers the games send. Filled by e-AmuseLink from data built
-- into the program (internal/catalog) and replaced as a whole when that data changes; it holds no player data and
-- nothing in the game tables refers to it.

-- The catalog data now stored: one row.
CREATE TABLE catalog_info (
    id INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    data_version INTEGER NOT NULL
);

-- A song's title in one generation's games (family: the table prefix, such as gf10dm9), by the 4-digit code the
-- games use for the song's files. The code names the same song in every game; the spelling of its title differs
-- between generations, so each has its own.
CREATE TABLE catalog_song (
    family TEXT NOT NULL,
    code INTEGER NOT NULL,
    title TEXT NOT NULL,
    title_complete INTEGER NOT NULL, -- 0 when the only known title fills a 15-character field and may be cut short
    PRIMARY KEY (family, code)
);

-- What a stored song number means in one generation's tables (family: the table prefix). kind is the column:
-- musicid, musicnum, music_num or netid.
CREATE TABLE catalog_song_number (
    family TEXT NOT NULL,
    kind TEXT NOT NULL,
    number INTEGER NOT NULL,
    code INTEGER NOT NULL,
    PRIMARY KEY (family, kind, number)
);

-- A course, by the number stored in courseid (the crsid the game sends).
CREATE TABLE catalog_course (
    family TEXT NOT NULL,
    number INTEGER NOT NULL,
    name TEXT NOT NULL,
    PRIMARY KEY (family, number)
);

-- The songs of a course, in order.
CREATE TABLE catalog_course_song (
    family TEXT NOT NULL,
    number INTEGER NOT NULL,
    position INTEGER NOT NULL,
    code INTEGER NOT NULL,
    PRIMARY KEY (family, number, position)
);
;
CREATE TABLE core_pcbid (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    pcbid TEXT NOT NULL UNIQUE,
    status INTEGER NOT NULL -- 0 = not enabled, 1 = enabled, 2 = blacklisted
);

CREATE TABLE core_assigned_card_numbers (
    number TEXT NOT NULL,
    label TEXT NOT NULL,
    PRIMARY KEY(number, label)
);
;
CREATE TABLE gf10dm9_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    name TEXT NOT NULL,
    pass VARCHAR(4) NOT NULL,
    type INTEGER NOT NULL DEFAULT 0,
    update_flag INTEGER NOT NULL DEFAULT 0, -- TODO: What is this?
    recovery INTEGER NOT NULL DEFAULT 0,
    -- game_type text,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, cardid)
);

CREATE TABLE gf10dm9_puzzle (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    puzzle_no INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    hidden INTEGER NOT NULL,

    PRIMARY KEY(game_type, cardid, puzzle_no)
);

CREATE TABLE gf10dm9_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    cardid TEXT NOT NULL,
    game_type INTEGER NOT NULL,

    netid INTEGER NOT NULL DEFAULT -1,
    courseid INTEGER NOT NULL DEFAULT -1,
    seq_mode INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    score INTEGER NOT NULL,
    clear INTEGER NOT NULL,
    combo INTEGER NOT NULL,
    skill INTEGER NOT NULL,
    perc INTEGER NOT NULL,
    irall INTEGER NOT NULL DEFAULT 0, -- TODO: Remove these defaults before release
    ircom INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER -- Unix time (UTC) the result was stored; NULL for results stored before schema version 2
);

CREATE TABLE gf10dm9_shops (
    game_type INTEGER NOT NULL,
    sid VARCHAR(12) NOT NULL,

    name VARCHAR(16) NOT NULL,
    pref INTEGER NOT NULL,
    points INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY (game_type, sid)
);

CREATE TABLE gf10dm9_ex_progress (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,
    exid INTEGER NOT NULL,

    clear INTEGER NOT NULL DEFAULT 0,
    seen INTEGER NOT NULL DEFAULT 0,

    serial INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY (game_type, cardid, exid)
);
;
CREATE TABLE gf11dm10_card_profile (
    game_type INTEGER NOT NULL DEFAULT 0,
    gdid INTEGER NOT NULL,

    cardid TEXT NOT NULL,
    -- The game's Internet Ranking registration ID: 10 characters the game derives from the card number and the PIN
    -- just before cardregist. Distinct cards can derive the same one, so it is not an identity (see migrationV4).
    irid TEXT NOT NULL,
    name TEXT NOT NULL,
    pass VARCHAR(4) NOT NULL,
    type INTEGER NOT NULL DEFAULT 0,
    update_flag INTEGER NOT NULL DEFAULT 0, -- TODO: What is this?
    puzzle_no INTEGER NOT NULL DEFAULT 0,
    recovery INTEGER NOT NULL DEFAULT 0,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, gdid),
    UNIQUE(game_type, cardid)
);

CREATE TABLE gf11dm10_puzzle (
    game_type INTEGER NOT NULL DEFAULT 0,
    gdid INTEGER NOT NULL,

    puzzle_no INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    hidden INTEGER NOT NULL,

    PRIMARY KEY(game_type, gdid, puzzle_no)
);

CREATE TABLE gf11dm10_lands (
    game_type INTEGER NOT NULL DEFAULT 0,
    team INTEGER NOT NULL PRIMARY KEY,
    round INTEGER NOT NULL,
    area INTEGER NOT NULL,
    hidden INTEGER NOT NULL,
    point INTEGER NOT NULL,
    spoint INTEGER NOT NULL
);

CREATE TABLE gf11dm10_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    gdid INTEGER NOT NULL,
    game_type INTEGER NOT NULL DEFAULT 0,

    netid INTEGER NOT NULL DEFAULT -1,
    courseid INTEGER NOT NULL DEFAULT -1,
    seq_mode INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    score INTEGER NOT NULL,
    clear INTEGER NOT NULL,
    combo INTEGER NOT NULL,
    skill INTEGER NOT NULL,
    perc INTEGER NOT NULL,
    irall INTEGER NOT NULL DEFAULT 0,
    ircom INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER -- Unix time (UTC) the result was stored; NULL for results stored before schema version 2
);

CREATE TABLE gf11dm10_shops (
    game_type INTEGER NOT NULL DEFAULT 0,
    sid VARCHAR(12) NOT NULL,

    name VARCHAR(16) NOT NULL,
    pref INTEGER NOT NULL,
    points INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY (game_type, sid)
);
;
CREATE TABLE gf8dm7_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    score INTEGER NOT NULL,
    created_at INTEGER -- Unix time (UTC) the result was stored; NULL for results stored before schema version 2
);

CREATE TABLE gf8dm7_ranked_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    score INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    name TEXT NOT NULL,
    created_at INTEGER -- Unix time (UTC) the result was stored; NULL for results stored before schema version 2
);

CREATE TABLE gf8dm7_favorites (
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,

    count INTEGER NOT NULL,

    PRIMARY KEY(game_type, musicid)
);

CREATE TABLE gf8dm7_shops (
    game_type INTEGER NOT NULL,
    pref INTEGER NOT NULL,
    name TEXT NOT NULL,

    points INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY(game_type, pref, name)
);

CREATE TABLE gf8dm7_messages (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    game_type INTEGER NOT NULL,

    enabled INTEGER NOT NULL,
    message TEXT NOT NULL
);

CREATE TABLE gf8dm7_demomusic (
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,

    PRIMARY KEY(game_type, musicid)
);
;
CREATE TABLE gf8dm7puv_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    name TEXT NOT NULL,
    color INTEGER NOT NULL,
    recovery INTEGER NOT NULL,
    styles INTEGER NOT NULL,
    hidden INTEGER NOT NULL,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, cardid)
);

CREATE TABLE gf8dm7puv_puzzles (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    number INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    out INTEGER NOT NULL,

    PRIMARY KEY(game_type, cardid, number)
);

CREATE TABLE gf8dm7puv_favorites (
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,

    count INTEGER NOT NULL,

    PRIMARY KEY(game_type, musicid)
);

CREATE TABLE gf8dm7puv_shops (
    game_type INTEGER NOT NULL,
    pref INTEGER NOT NULL,
    name TEXT NOT NULL,

    points INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY(game_type, pref, name)
);

CREATE TABLE gf8dm7puv_shop_machines (
    game_type INTEGER NOT NULL,
    pcbid TEXT NOT NULL,

    pref INTEGER NOT NULL,
    name TEXT NOT NULL,

    PRIMARY KEY(game_type, pcbid)
);

CREATE TABLE gf8dm7puv_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    cardid TEXT NOT NULL,
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,
    musicnum INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    score INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    clear INTEGER NOT NULL,
    skill INTEGER NOT NULL,
    combo INTEGER NOT NULL,
    encore INTEGER NOT NULL DEFAULT 0,
    extra INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER -- Unix time (UTC) the result was stored; NULL for results stored before schema version 2
);

CREATE TABLE gf8dm7puv_messages (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    game_type INTEGER NOT NULL,

    enabled INTEGER NOT NULL,
    message TEXT NOT NULL
);

CREATE TABLE gf8dm7puv_demomusic (
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,

    PRIMARY KEY(game_type, musicid)
);
;
CREATE TABLE gf9dm8_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    name TEXT NOT NULL,
    recovery INTEGER NOT NULL,
    styles INTEGER NOT NULL,
    hidden INTEGER NOT NULL,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER, -- Unix time (UTC) the profile was made; NULL for profiles made before schema version 2
    updated_at INTEGER, -- Unix time (UTC) a game last changed the profile; NULL until then

    PRIMARY KEY(game_type, cardid)
);

CREATE TABLE gf9dm8_puzzles (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL,

    number INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    out INTEGER NOT NULL,

    PRIMARY KEY(game_type, cardid, number)
);

CREATE TABLE gf9dm8_favorites (
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,

    count INTEGER NOT NULL,

    PRIMARY KEY(game_type, musicid)
);

CREATE TABLE gf9dm8_shops (
    game_type INTEGER NOT NULL,
    pref INTEGER NOT NULL,
    name TEXT NOT NULL,

    points INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY(game_type, pref, name)
);

CREATE TABLE gf9dm8_shop_machines (
    game_type INTEGER NOT NULL,
    pcbid TEXT NOT NULL,

    pref INTEGER NOT NULL,
    name TEXT NOT NULL,

    PRIMARY KEY(game_type, pcbid)
);

CREATE TABLE gf9dm8_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    cardid TEXT NOT NULL,
    game_type INTEGER NOT NULL,

    music_num INTEGER NOT NULL,
    seq_mode INTEGER NOT NULL,
    score INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    clear INTEGER NOT NULL,
    skill INTEGER NOT NULL,
    combo INTEGER NOT NULL,
    encore INTEGER NOT NULL DEFAULT 0,
    extra INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER -- Unix time (UTC) the result was stored; NULL for results stored before schema version 2
);

CREATE TABLE gf9dm8_messages (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    game_type INTEGER NOT NULL,

    enabled INTEGER NOT NULL,
    message TEXT NOT NULL
);

CREATE TABLE gf9dm8_demomusic (
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,

    PRIMARY KEY(game_type, musicid)
);
