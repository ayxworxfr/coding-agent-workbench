"""SQLite persistence for session mappings, active runs and event dedupe."""

from __future__ import annotations

import asyncio
import logging
import sqlite3
import time
from dataclasses import dataclass
from pathlib import Path

log = logging.getLogger(__name__)

_DEDUPE_TTL = 7 * 24 * 3600
_DEDUPE_CLEAN_EVERY = 500


@dataclass(frozen=True)
class SessionRecord:
    session_key: str
    chat_id: str | None
    last_message_id: str | None
    model_id: str
    provider: str
    workdir: str
    updated_at: int


@dataclass(frozen=True)
class RunRecord:
    session_key: str
    chat_id: str
    assistant_message_id: str
    feishu_chat_id: str
    reply_to_message_id: str
    card_message_id: str | None
    card_in_thread: bool
    created_at: int


class BridgeStore:
    def __init__(self, path: str) -> None:
        if path != ":memory:":
            Path(path).parent.mkdir(parents=True, exist_ok=True)
        self._db = sqlite3.connect(path, check_same_thread=False)
        self._db.row_factory = sqlite3.Row
        self._db.execute("PRAGMA journal_mode=WAL")
        self._db.execute("PRAGMA busy_timeout=5000")
        self._db.executescript(
            """
            CREATE TABLE IF NOT EXISTS sessions (
                session_key     TEXT PRIMARY KEY,
                chat_id         TEXT,
                last_message_id TEXT,
                model_id        TEXT NOT NULL DEFAULT '',
                provider        TEXT NOT NULL DEFAULT '',
                workdir         TEXT NOT NULL DEFAULT '',
                updated_at      INTEGER NOT NULL
            );
            CREATE TABLE IF NOT EXISTS runs (
                session_key           TEXT PRIMARY KEY,
                chat_id               TEXT NOT NULL,
                assistant_message_id  TEXT NOT NULL,
                feishu_chat_id        TEXT NOT NULL DEFAULT '',
                reply_to_message_id   TEXT NOT NULL DEFAULT '',
                card_message_id       TEXT,
                card_in_thread        INTEGER NOT NULL DEFAULT 0,
                created_at            INTEGER NOT NULL
            );
            CREATE TABLE IF NOT EXISTS processed_messages (
                message_id TEXT PRIMARY KEY,
                created_at INTEGER NOT NULL
            );
            """
        )
        # Small forward migrations for databases created by earlier versions.
        run_columns = {row[1] for row in self._db.execute("PRAGMA table_info(runs)")}
        for name, definition in (
            ("feishu_chat_id", "TEXT NOT NULL DEFAULT ''"),
            ("reply_to_message_id", "TEXT NOT NULL DEFAULT ''"),
        ):
            if name not in run_columns:
                self._db.execute(f"ALTER TABLE runs ADD COLUMN {name} {definition}")
        session_columns = {row[1] for row in self._db.execute("PRAGMA table_info(sessions)")}
        if "provider" not in session_columns:
            self._db.execute("ALTER TABLE sessions ADD COLUMN provider TEXT NOT NULL DEFAULT ''")
        self._db.commit()
        self._lock = asyncio.Lock()
        self._dedupe_inserts = 0

    def close(self) -> None:
        self._db.close()

    # -- sessions ----------------------------------------------------------

    async def get_session(self, session_key: str) -> SessionRecord | None:
        async with self._lock:
            row = self._db.execute(
                "SELECT * FROM sessions WHERE session_key = ?", (session_key,)
            ).fetchone()
        return _session(row) if row else None

    async def save_chat(
        self,
        session_key: str,
        *,
        chat_id: str,
        last_message_id: str,
        model_id: str,
        provider: str,
        workdir: str,
    ) -> None:
        async with self._lock:
            self._db.execute(
                """
                INSERT INTO sessions
                    (session_key, chat_id, last_message_id, model_id, provider, workdir,
                     updated_at)
                VALUES (?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(session_key) DO UPDATE SET
                    chat_id = excluded.chat_id,
                    last_message_id = excluded.last_message_id,
                    model_id = excluded.model_id,
                    provider = excluded.provider,
                    workdir = excluded.workdir,
                    updated_at = excluded.updated_at
                """,
                (
                    session_key,
                    chat_id,
                    last_message_id,
                    model_id,
                    provider,
                    workdir,
                    int(time.time()),
                ),
            )
            self._db.commit()

    async def clear_chat(self, session_key: str, *, keep_workdir: bool = True) -> None:
        async with self._lock:
            if keep_workdir:
                self._db.execute(
                    """
                    UPDATE sessions
                    SET chat_id = NULL, last_message_id = NULL, updated_at = ?
                    WHERE session_key = ?
                    """,
                    (int(time.time()), session_key),
                )
            else:
                self._db.execute("DELETE FROM sessions WHERE session_key = ?", (session_key,))
            self._db.commit()

    async def set_workdir(self, session_key: str, workdir: str) -> None:
        async with self._lock:
            self._db.execute(
                """
                INSERT INTO sessions
                    (session_key, chat_id, last_message_id, model_id, workdir, updated_at)
                VALUES (?, NULL, NULL, '', ?, ?)
                ON CONFLICT(session_key) DO UPDATE SET
                    chat_id = NULL,
                    last_message_id = NULL,
                    workdir = excluded.workdir,
                    updated_at = excluded.updated_at
                """,
                (session_key, workdir, int(time.time())),
            )
            self._db.commit()

    async def set_agent(self, session_key: str, provider: str) -> None:
        """Select an agent provider for the next conversation, keeping the workdir."""
        async with self._lock:
            self._db.execute(
                """
                INSERT INTO sessions
                    (session_key, chat_id, last_message_id, model_id, provider, workdir,
                     updated_at)
                VALUES (?, NULL, NULL, '', ?, '', ?)
                ON CONFLICT(session_key) DO UPDATE SET
                    chat_id = NULL,
                    last_message_id = NULL,
                    model_id = '',
                    provider = excluded.provider,
                    updated_at = excluded.updated_at
                """,
                (session_key, provider, int(time.time())),
            )
            self._db.commit()

    # -- runs --------------------------------------------------------------

    async def save_run(self, run: RunRecord) -> None:
        async with self._lock:
            self._db.execute(
                """
                INSERT INTO runs (session_key, chat_id, assistant_message_id, feishu_chat_id,
                                  reply_to_message_id, card_message_id, card_in_thread, created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(session_key) DO UPDATE SET
                    chat_id = excluded.chat_id,
                    assistant_message_id = excluded.assistant_message_id,
                    feishu_chat_id = excluded.feishu_chat_id,
                    reply_to_message_id = excluded.reply_to_message_id,
                    card_message_id = excluded.card_message_id,
                    card_in_thread = excluded.card_in_thread,
                    created_at = excluded.created_at
                """,
                (
                    run.session_key,
                    run.chat_id,
                    run.assistant_message_id,
                    run.feishu_chat_id,
                    run.reply_to_message_id,
                    run.card_message_id,
                    int(run.card_in_thread),
                    run.created_at,
                ),
            )
            self._db.commit()

    async def delete_run(self, session_key: str) -> None:
        async with self._lock:
            self._db.execute("DELETE FROM runs WHERE session_key = ?", (session_key,))
            self._db.commit()

    async def list_runs(self) -> list[RunRecord]:
        async with self._lock:
            rows = self._db.execute("SELECT * FROM runs").fetchall()
        return [
            RunRecord(
                session_key=row["session_key"],
                chat_id=row["chat_id"],
                assistant_message_id=row["assistant_message_id"],
                feishu_chat_id=row["feishu_chat_id"],
                reply_to_message_id=row["reply_to_message_id"],
                card_message_id=row["card_message_id"],
                card_in_thread=bool(row["card_in_thread"]),
                created_at=int(row["created_at"]),
            )
            for row in rows
        ]

    # -- dedupe ------------------------------------------------------------

    async def mark_message(self, message_id: str) -> bool:
        """Return True the first time a message id is seen."""
        async with self._lock:
            cursor = self._db.execute(
                "INSERT OR IGNORE INTO processed_messages (message_id, created_at) VALUES (?, ?)",
                (message_id, int(time.time())),
            )
            self._db.commit()
            self._dedupe_inserts += 1
            if self._dedupe_inserts >= _DEDUPE_CLEAN_EVERY:
                self._dedupe_inserts = 0
                self._db.execute(
                    "DELETE FROM processed_messages WHERE created_at < ?",
                    (int(time.time()) - _DEDUPE_TTL,),
                )
                self._db.commit()
            return cursor.rowcount == 1


def _session(row: sqlite3.Row) -> SessionRecord:
    return SessionRecord(
        session_key=row["session_key"],
        chat_id=row["chat_id"],
        last_message_id=row["last_message_id"],
        model_id=row["model_id"],
        provider=row["provider"],
        workdir=row["workdir"],
        updated_at=int(row["updated_at"]),
    )
