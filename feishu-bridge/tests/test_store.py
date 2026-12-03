from bridge.store import BridgeStore, RunRecord


async def test_session_mapping_survives_clear() -> None:
    store = BridgeStore(":memory:")
    try:
        await store.save_chat(
            "oc_1",
            chat_id="chat_1",
            last_message_id="msg_1",
            model_id="agent:x",
            provider="claude-code",
            workdir="/workspace",
        )
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.chat_id == "chat_1"
        assert session.provider == "claude-code"
        assert session.workdir == "/workspace"

        await store.clear_chat("oc_1")
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.chat_id is None
        assert session.last_message_id is None
        assert session.workdir == "/workspace"

        await store.set_workdir("oc_1", "/other")
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.chat_id is None
        assert session.provider == "claude-code"
        assert session.workdir == "/other"

        await store.set_agent("oc_1", "codex")
        session = await store.get_session("oc_1")
        assert session is not None
        assert session.chat_id is None
        assert session.provider == "codex"
        assert session.workdir == "/other"
    finally:
        store.close()


async def test_runs_round_trip() -> None:
    store = BridgeStore(":memory:")
    try:
        record = RunRecord(
            session_key="oc_1",
            chat_id="chat_1",
            assistant_message_id="msg_1",
            feishu_chat_id="oc_1",
            reply_to_message_id="om_1",
            card_message_id="om_card",
            card_in_thread=False,
            created_at=1,
        )
        await store.save_run(record)
        runs = await store.list_runs()
        assert runs == [record]

        record2 = RunRecord(**{**record.__dict__, "card_message_id": "om_card2"})
        await store.save_run(record2)
        assert (await store.list_runs())[0].card_message_id == "om_card2"

        await store.delete_run("oc_1")
        assert await store.list_runs() == []
    finally:
        store.close()


async def test_message_dedupe() -> None:
    store = BridgeStore(":memory:")
    try:
        assert await store.mark_message("m1") is True
        assert await store.mark_message("m1") is False
        assert await store.mark_message("m2") is True
    finally:
        store.close()
