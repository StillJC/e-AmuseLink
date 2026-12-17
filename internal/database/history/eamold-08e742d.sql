-- eamold schema at upstream commit 08e742db7fb88e4e0424fff6dcfa329acf7282a3
-- Each file below is git show 08e742d:<file>, in this order.
-- file: services/core/sql/schema.sql
-- file: services/gf10/sql/schema.sql
-- file: services/gf11/sql/schema.sql
-- file: services/gf8/sql/schema.sql
-- file: services/gf8puv/sql/schema.sql
-- file: services/gf9/sql/schema.sql

-- services/core/sql/schema.sql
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

-- services/gf10/sql/schema.sql
CREATE TABLE gf10dm9_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL UNIQUE,

    name TEXT NOT NULL,
    pass VARCHAR(4) NOT NULL,
    type INTEGER NOT NULL DEFAULT 0,
    update_flag INTEGER NOT NULL DEFAULT 0, -- TODO: What is this?
    recovery INTEGER NOT NULL DEFAULT 0,
    -- game_type text,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,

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
    ircom INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE gf10dm9_shops (
    game_type INTEGER NOT NULL,
    sid VARCHAR(12) NOT NULL,

    name VARCHAR(16) NOT NULL,
    pref INTEGER NOT NULL,
    points INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY (game_type, sid)
);


-- services/gf11/sql/schema.sql
CREATE TABLE gf11dm10_card_profile (
    game_type INTEGER NOT NULL DEFAULT 0,
    gdid INTEGER NOT NULL,

    cardid TEXT NOT NULL UNIQUE,
    irid TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    pass VARCHAR(4) NOT NULL,
    type INTEGER NOT NULL DEFAULT 0,
    update_flag INTEGER NOT NULL DEFAULT 0, -- TODO: What is this?
    puzzle_no INTEGER NOT NULL DEFAULT 0,
    recovery INTEGER NOT NULL DEFAULT 0,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY(game_type, gdid)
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
    ircom INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE gf11dm10_shops (
    game_type INTEGER NOT NULL DEFAULT 0,
    sid VARCHAR(12) NOT NULL,

    name VARCHAR(16) NOT NULL,
    pref INTEGER NOT NULL,
    points INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY (game_type, sid)
);

-- services/gf8/sql/schema.sql
CREATE TABLE gf8dm7_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    score INTEGER NOT NULL
);

CREATE TABLE gf8dm7_ranked_scores (
    id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    game_type INTEGER NOT NULL,
    musicid INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    score INTEGER NOT NULL,
    flags INTEGER NOT NULL,
    name TEXT NOT NULL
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

-- services/gf8puv/sql/schema.sql
CREATE TABLE gf8dm7puv_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL UNIQUE,

    name TEXT NOT NULL,
    color INTEGER NOT NULL,
    recovery INTEGER NOT NULL,
    styles INTEGER NOT NULL,
    hidden INTEGER NOT NULL,
    expired INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY(game_type, cardid)
);

CREATE TABLE gf8dm7puv_puzzles (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL UNIQUE,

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
    extra INTEGER NOT NULL DEFAULT 0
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

-- services/gf9/sql/schema.sql
CREATE TABLE gf9dm8_card_profile (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL UNIQUE,

    name TEXT NOT NULL,
    recovery INTEGER NOT NULL,
    styles INTEGER NOT NULL,
    hidden INTEGER NOT NULL,
    skill INTEGER NOT NULL DEFAULT 0,
    expired INTEGER NOT NULL DEFAULT 0,

    PRIMARY KEY(game_type, cardid)
);

CREATE TABLE gf9dm8_puzzles (
    game_type INTEGER NOT NULL,
    cardid TEXT NOT NULL UNIQUE,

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
    extra INTEGER NOT NULL DEFAULT 0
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
