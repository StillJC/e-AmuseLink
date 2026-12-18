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
