"""Verify the Cherri-compiled HomeAgent文件助手 workflow graph across all branches."""
import plistlib
import re
import tempfile
import unittest
from pathlib import Path

from shortcuts import build_file_helper
from shortcuts.shortcut_runner import ShortcutRunner

ROOT = Path(__file__).resolve().parent.parent
SOURCE = ROOT / "shortcuts" / "HomeAgent文件助手.cherri"
ARTIFACT = ROOT / "shortcuts" / "HomeAgent文件助手.unsigned.plist"
BUILD_SH = ROOT / "shortcuts" / "build-file-helper.sh"
HELPER_PY = ROOT / "shortcuts" / "build_file_helper.py"
RUNNER_PY = ROOT / "shortcuts" / "shortcut_runner.py"


class HomeAgentShortcutTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflow = plistlib.loads(ARTIFACT.read_bytes())

    def _base_fs(self):
        return {
            "HomeAgent-server.txt": "https://homeagent.rokilai.online",
            "HomeAgent-token.txt": "test-token-only",
        }

    def _run(self, workflow=None, **kwargs):
        kwargs.setdefault("files_fs", self._base_fs())
        runner = ShortcutRunner(workflow or self.workflow, **kwargs)
        runner.run()
        return runner

    def test_metadata_graph_integrity_and_no_secrets(self):
        wf = self.workflow
        self.assertEqual(wf["WFWorkflowTypes"], ["ActionExtension"])
        self.assertTrue(wf["WFWorkflowHasShortcutInputVariables"])
        self.assertNotIn("WFWorkflowNoInputBehavior", wf)
        classes = set(wf["WFWorkflowInputContentItemClasses"])
        for required in ("WFGenericFileContentItem", "WFImageContentItem", "WFAVAssetContentItem",
                         "WFPDFContentItem", "WFStringContentItem", "WFURLContentItem"):
            self.assertIn(required, classes)

        for path in (SOURCE, ARTIFACT, BUILD_SH, HELPER_PY, RUNNER_PY):
            text = path.read_text(encoding="utf-8")
            self.assertIsNone(re.search(r"agt_file_[A-Za-z0-9_-]{10,}", text), f"Unexpected secret literal in {path}")

        known_uuids, cond_groups, form_uploads, json_links = set(), set(), [], []

        def check_refs(node):
            if isinstance(node, dict):
                if node.get("Type") == "ActionOutput":
                    self.assertIn(node["OutputUUID"], known_uuids)
                for v in node.values():
                    check_refs(v)
            elif isinstance(node, list):
                for item in node:
                    check_refs(item)

        for action in wf["WFWorkflowActions"]:
            ident = action["WFWorkflowActionIdentifier"]
            params = action.get("WFWorkflowActionParameters", {})
            check_refs(params)
            if "UUID" in params:
                self.assertNotIn(params["UUID"], known_uuids)
                known_uuids.add(params["UUID"])
            if ident.endswith(".conditional") and params.get("WFControlFlowMode") == 0:
                gid = params["GroupingIdentifier"]
                self.assertNotIn(gid, cond_groups)
                cond_groups.add(gid)
            if ident == "is.workflow.actions.downloadurl":
                if params.get("WFHTTPBodyType") == "Form":
                    form_uploads.append(params)
                elif params.get("WFHTTPBodyType") == "JSON":
                    json_links.append(params)

        self.assertEqual(len(form_uploads), 2)
        for params in form_uploads:
            items = params["WFFormValues"]["Value"]["WFDictionaryFieldValueItems"]
            self.assertEqual(len(items), 1)
            file_item = items[0]
            self.assertEqual(file_item["WFKey"]["Value"]["string"], "file")
            self.assertEqual(file_item["WFItemType"], 5)
            self.assertEqual(file_item["WFValue"]["WFSerializationType"], "WFTokenAttachmentParameterState")
            self.assertEqual(file_item["WFValue"]["Value"]["WFSerializationType"], "WFTextTokenAttachment")

        self.assertGreaterEqual(len(json_links), 6)
        for params in json_links:
            items = params["WFJSONValues"]["Value"]["WFDictionaryFieldValueItems"]
            self.assertEqual(items[0]["WFKey"]["Value"]["string"], "expires_in_seconds")
            self.assertEqual(items[0]["WFItemType"], 3)

    def test_empty_directory_stops_cleanly(self):
        empty_resp = {"files": [], "quota_bytes": 21474836480, "used_bytes": 0, "reserved_bytes": 0}
        runner = self._run(menu_choices=["查看文件"], http_handler=lambda m, u, h, b: empty_resp)
        self.assertEqual(
            runner.requests,
            [("GET", "https://homeagent.rokilai.online/api/v1/files", {"Authorization": "Bearer test-token-only"}, None, None)],
        )
        self.assertEqual(runner.displays, ["当前中转站暂无文件"])
        self.assertEqual(runner.saved_files, [])
        self.assertIsNone(runner.clipboard)

    def test_unauthorized_quick_token_update_and_503_error(self):
        updated = self._run(
            menu_choices=["查看文件", "立即更新令牌"],
            prompts=["  refreshed-token \n "],
            http_handler=lambda m, u, h, b: {"error": "unauthorized"},
        )
        self.assertEqual(len(updated.requests), 1)
        self.assertEqual(updated.files_fs["HomeAgent-token.txt"], "refreshed-token")
        self.assertEqual(updated.displays, ["新令牌已保存，请重新运行快捷指令。"])

        cancelled = self._run(
            menu_choices=["查看文件", "取消"],
            http_handler=lambda m, u, h, b: {"error": "unauthorized"},
        )
        self.assertEqual(cancelled.files_fs["HomeAgent-token.txt"], "test-token-only")
        self.assertEqual(cancelled.displays, [])

        unavailable = self._run(
            menu_choices=["查看文件"],
            http_handler=lambda m, u, h, b: {"error": "file_service_unavailable"},
        )
        self.assertEqual(unavailable.files_fs["HomeAgent-token.txt"], "test-token-only")
        self.assertEqual(unavailable.displays, ["获取文件列表失败：file_service_unavailable"])

    def test_cancelled_picker_stops_without_download_or_link(self):
        non_empty = {"files": [{"id": "file_123", "name": "demo.txt"}]}
        runner = self._run(
            menu_choices=["查看文件"],
            list_chooser=lambda items: None,
            http_handler=lambda m, u, h, b: non_empty,
        )
        self.assertEqual(len(runner.requests), 1)
        self.assertEqual(runner.displays, [])
        self.assertEqual(runner.saved_files, [])
        self.assertIsNone(runner.clipboard)

    def test_view_file_download_mac_and_ios(self):
        def handler(method, url, headers, body):
            if url.endswith("/api/v1/files"):
                return {"files": [{"id": "file_abc", "name": "report.pdf"}]}
            if url.endswith("/api/v1/files/file_abc/download"):
                return b"PDFDATA"
            raise AssertionError(url)

        mac = self._run(menu_choices=["查看文件", "下载并查看"], http_handler=handler, device_model="Mac14,2")
        self.assertEqual(len(mac.requests), 2)
        self.assertEqual(mac.requests[1][1], "https://homeagent.rokilai.online/api/v1/files/file_abc/download")
        self.assertEqual(len(mac.saved_files), 1)
        self.assertTrue(mac.saved_files[0]["ask_where_to_save"])
        self.assertEqual(len(mac.revealed), 1)
        self.assertEqual(mac.previewed, [])

        ios = self._run(menu_choices=["查看文件", "下载并查看"], http_handler=handler, device_model="iPhone15,4")
        self.assertEqual(ios.revealed, [])
        self.assertEqual(len(ios.previewed), 1)

    def test_create_share_link_all_durations_copy_before_show_and_errors(self):
        expected_url = "https://homeagent.rokilai.online/api/v1/public/files/file_abc/download?token=pub"
        durations = [("10 分钟", 600), ("1 小时", 3600), ("24 小时", 86400), ("7 天", 604800)]
        for label, seconds in durations:
            with self.subTest(label=label, seconds=seconds):
                runner = self._run(
                    menu_choices=["查看文件", "创建分享链接", label],
                    http_handler=lambda m, u, h, b: {"files": [{"id": "file_abc", "name": "video.mp4"}]}
                    if m == "GET" else {"id": "lnk_1", "download_url": expected_url},
                )
                self.assertEqual(
                    runner.requests[1],
                    ("POST", "https://homeagent.rokilai.online/api/v1/files/file_abc/links",
                     {"Authorization": "Bearer test-token-only"}, "JSON", {"expires_in_seconds": seconds}),
                )
                self.assertEqual(runner.clipboard, expected_url)
                self.assertEqual(runner.displays, [f"分享链接已复制到剪贴板：\n{expected_url}"])
                self.assertLess(
                    runner.events.index(("clipboard", expected_url)),
                    runner.events.index(("show", f"分享链接已复制到剪贴板：\n{expected_url}")),
                )

        link_err = self._run(
            menu_choices=["查看文件", "创建分享链接", "24 小时"],
            http_handler=lambda m, u, h, b: {"files": [{"id": "file_abc", "name": "video.mp4"}]}
            if m == "GET" else {"error": "not_found"},
        )
        self.assertIsNone(link_err.clipboard)
        self.assertEqual(link_err.displays, ["创建分享链接失败：not_found"])

    def test_share_sheet_single_multi_and_quick_share(self):
        pub_url = "https://homeagent.rokilai.online/api/v1/public/files/file_1/download?token=pub"

        def handler(method, url, headers, body):
            if url.endswith("/api/v1/files"):
                idx = handler.n = getattr(handler, "n", 0) + 1
                return {"id": f"file_{idx}", "name": f"img_{idx}.jpg"}
            if url.endswith("/api/v1/files/file_1/links"):
                return {"id": "lnk_1", "download_url": pub_url}
            raise AssertionError(url)

        single_done = self._run(shared_input="p1", menu_choices=["完成"], http_handler=handler)
        self.assertEqual(len(single_done.requests), 1)
        self.assertEqual(single_done.requests[0][4], {"file": "p1"})
        self.assertIsNone(single_done.clipboard)

        handler.n = 0
        single_link = self._run(
            shared_input="p1",
            menu_choices=["创建分享链接（24小时）并复制"],
            http_handler=handler,
        )
        self.assertEqual(len(single_link.requests), 2)
        self.assertEqual(single_link.requests[1][4], {"expires_in_seconds": 86400})
        self.assertEqual(single_link.clipboard, pub_url)
        self.assertLess(
            single_link.events.index(("clipboard", pub_url)),
            single_link.events.index(("show", f"分享链接已复制到剪贴板：\n{pub_url}")),
        )

        handler.n = 0
        batch = self._run(shared_input=["p1", "p2"], http_handler=handler)
        self.assertEqual([r[4] for r in batch.requests], [{"file": "p1"}, {"file": "p2"}])
        self.assertEqual(batch.displays, ["已上传：img_1.jpg\n已上传：img_2.jpg"])

    def test_menu_upload_multi_and_unauthorized_recovery(self):
        created = {"id": "file_m", "name": "doc.pdf"}
        multi = self._run(
            menu_choices=["上传文件"],
            selected_file=["f1", "f2"],
            http_handler=lambda m, u, h, b: created,
        )
        self.assertEqual([r[4] for r in multi.requests], [{"file": "f1"}, {"file": "f2"}])
        self.assertEqual(multi.displays, ["已上传：doc.pdf\n已上传：doc.pdf"])

        reauth = self._run(
            menu_choices=["上传文件", "立即更新令牌"],
            selected_file="f1",
            prompts=["  new-batch-token  "],
            http_handler=lambda m, u, h, b: {"error": "unauthorized"},
        )
        self.assertEqual(reauth.files_fs["HomeAgent-token.txt"], "new-batch-token")
        self.assertEqual(reauth.displays, ["新令牌已保存，请重新运行快捷指令。"])

    def test_config_sanitization_and_split_settings(self):
        dirty_fs = {
            "HomeAgent-server.txt": "  https://homeagent.rokilai.online/// \n",
            "HomeAgent-token.txt": "  test-token-only \n ",
        }
        clean_req = self._run(files_fs=dirty_fs, menu_choices=["查看文件"], http_handler=lambda m, u, h, b: {"files": []})
        self.assertEqual(
            clean_req.requests,
            [("GET", "https://homeagent.rokilai.online/api/v1/files", {"Authorization": "Bearer test-token-only"}, None, None)],
        )

        tok_only = self._run(menu_choices=["设置", "仅更新令牌"], prompts=["  tok2 \n"])
        self.assertEqual(tok_only.files_fs["HomeAgent-token.txt"], "tok2")
        self.assertEqual(tok_only.files_fs["HomeAgent-server.txt"], "https://homeagent.rokilai.online")
        self.assertEqual(tok_only.displays, ["专用令牌已保存，下次运行生效"])

        srv_only = self._run(menu_choices=["设置", "仅更新服务地址"], prompts=[" https://next.example.com// "])
        self.assertEqual(srv_only.files_fs["HomeAgent-server.txt"], "https://next.example.com")
        self.assertEqual(srv_only.files_fs["HomeAgent-token.txt"], "test-token-only")
        self.assertEqual(srv_only.displays, ["服务地址已保存，下次运行生效"])

        all_cfg = self._run(menu_choices=["设置", "全部更新"], prompts=["https://a.example.com/", " tok3 "])
        self.assertEqual(all_cfg.files_fs["HomeAgent-server.txt"], "https://a.example.com")
        self.assertEqual(all_cfg.files_fs["HomeAgent-token.txt"], "tok3")
        self.assertEqual(all_cfg.displays, ["服务地址和令牌已保存，下次运行生效"])

        first_empty = self._run(files_fs={}, prompts=["  "])
        self.assertEqual(first_empty.displays, ["未填写服务地址，已取消。"])
        self.assertEqual(first_empty.saved_files, [])

    def test_real_compiler_patcher_and_apple_audit(self):
        with tempfile.TemporaryDirectory() as tmp_dir:
            compiled = Path(tmp_dir) / "compiled.plist"
            self.assertEqual(build_file_helper.build(SOURCE, compiled, sign=False), compiled.resolve())
            wf = plistlib.loads(compiled.read_bytes())
            r1 = self._run(wf, menu_choices=["查看文件"], http_handler=lambda m, u, h, b: {"files": []})
            self.assertEqual(r1.displays, ["当前中转站暂无文件"])


if __name__ == "__main__":
    unittest.main()
