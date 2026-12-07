"""Minimal faithful interpreter for Cherri-compiled Apple Shortcuts plist graphs."""
import re


class ShortcutRunner:
    """Execute a compiled Shortcuts workflow plist against mock I/O boundaries."""

    def __init__(self, workflow, *, shared_input=None, menu_choices=None, menu_choice=None,
                 files_fs=None, prompts=None, selected_file=None, list_chooser=None,
                 http_handler=None, device_model="MacBookPro18,3"):
        self.workflow = workflow
        self.shared_input = shared_input
        if menu_choices is not None:
            self.menu_choices = list(menu_choices)
        elif menu_choice is not None:
            self.menu_choices = [menu_choice]
        else:
            self.menu_choices = []
        self.files_fs = dict(files_fs or {})
        self.prompts = list(prompts or [])
        self.selected_file = selected_file
        self.list_chooser = list_chooser
        self.http_handler = http_handler or (lambda method, url, headers, body: {})
        self.device_model = device_model
        self.outputs, self.variables = {}, {}
        self.requests, self.displays, self.saved_files, self.revealed, self.previewed = [], [], [], [], []
        self.events = []
        self.clipboard = None

    def _resolve_ref(self, ref):
        ref_type = ref.get("Type")
        if ref_type == "ExtensionInput":
            return self.shared_input
        if ref_type == "ActionOutput":
            return self.outputs.get(ref["OutputUUID"])
        if ref_type == "Variable":
            return self.variables.get(ref["VariableName"])
        raise AssertionError(f"Unsupported ref: {ref}")

    def resolve(self, value):
        if not isinstance(value, dict):
            return value
        if value.get("Type") == "Variable":
            return self.resolve(value["Variable"])
        kind = value.get("WFSerializationType")
        if kind == "WFTextTokenAttachment":
            return self._resolve_ref(value["Value"])
        if kind == "WFTokenAttachmentParameterState":
            return self.resolve(value["Value"])
        if kind == "WFTextTokenString":
            text = value["Value"]["string"]
            for key, ref in sorted(value["Value"].get("attachmentsByRange", {}).items(), reverse=True):
                idx = int(key[1:].split(",")[0])
                val = self._resolve_ref(ref)
                if val is None:
                    piece = ""
                elif isinstance(val, list):
                    piece = "\n".join(str(x) for x in val)
                else:
                    piece = str(val)
                text = text[:idx] + piece + text[idx + 1:]
            return text
        if kind == "WFDictionaryFieldValue":
            out = {}
            for item in value["Value"]["WFDictionaryFieldValueItems"]:
                k, v = self.resolve(item["WFKey"]), self.resolve(item["WFValue"])
                if item.get("WFItemType") == 3 and isinstance(v, str) and v.isdigit():
                    v = int(v)
                out[k] = v
            return out
        raise AssertionError(f"Unsupported serialized value: {value}")

    def _eval_condition(self, params):
        val, cond = self.resolve(params["WFInput"]), params["WFCondition"]
        if cond == 100:
            return val not in (None, "", [])
        if cond == 101:
            return val in (None, "", [])
        if cond == 4:
            if "WFNumberValue" in params:
                return val == params["WFNumberValue"]
            return str(val or "") == params.get("WFConditionalActionString", "")
        if cond == 99:
            return params["WFConditionalActionString"] in str(val or "")
        raise AssertionError(f"Unsupported condition: {cond}")

    def run(self):
        actions = self.workflow["WFWorkflowActions"]
        idx, flow_stack, repeat_stack, last_value = 0, [], [], None
        is_active = lambda: all(frame["active"] for frame in flow_stack)

        while idx < len(actions):
            action = actions[idx]
            kind = action["WFWorkflowActionIdentifier"].removeprefix("is.workflow.actions.")
            p = action.get("WFWorkflowActionParameters", {})

            if kind == "conditional":
                mode = p["WFControlFlowMode"]
                if mode == 0:
                    parent = is_active()
                    matched = self._eval_condition(p) if parent else False
                    flow_stack.append({"kind": "if", "parent": parent, "matched": matched, "active": parent and matched})
                elif mode == 1:
                    top = flow_stack[-1]
                    top["active"] = top["parent"] and not top["matched"]
                elif mode == 2:
                    flow_stack.pop()
                idx += 1
                continue

            if kind == "choosefrommenu":
                mode = p["WFControlFlowMode"]
                if mode == 0:
                    parent = is_active()
                    choice = self.menu_choices.pop(0) if (parent and self.menu_choices) else None
                    flow_stack.append({"kind": "menu", "parent": parent, "choice": choice, "active": False})
                elif mode == 1:
                    top = flow_stack[-1]
                    top["active"] = top["parent"] and (p["WFMenuItemTitle"] == top["choice"])
                elif mode == 2:
                    flow_stack.pop()
                idx += 1
                continue

            if kind == "repeat.each":
                mode = p["WFControlFlowMode"]
                if mode == 0:
                    raw_items = self.resolve(p["WFInput"]) if is_active() else []
                    if raw_items in (None, ""):
                        items = []
                    elif isinstance(raw_items, list):
                        items = list(raw_items)
                    else:
                        items = [raw_items]
                    end_idx = self._find_matching_end(actions, idx, p["GroupingIdentifier"])
                    if not items:
                        if is_active() and "UUID" in actions[end_idx].get("WFWorkflowActionParameters", {}):
                            self.outputs[actions[end_idx]["WFWorkflowActionParameters"]["UUID"]] = []
                        idx = end_idx + 1
                        continue
                    repeat_stack.append({"start": idx, "items": items, "pos": 0, "results": []})
                    self.variables["Repeat Item"] = items[0]
                    last_value = None
                elif mode == 2:
                    frame = repeat_stack[-1]
                    frame["results"].append(last_value)
                    frame["pos"] += 1
                    if frame["pos"] < len(frame["items"]):
                        self.variables["Repeat Item"] = frame["items"][frame["pos"]]
                        last_value = None
                        idx = frame["start"] + 1
                        continue
                    repeat_stack.pop()
                    if "UUID" in p:
                        self.outputs[p["UUID"]] = frame["results"]
                idx += 1
                continue

            if not is_active() or kind == "nothing":
                idx += 1
                continue
            if kind == "exit":
                return
            if kind == "setvariable":
                self.variables[p["WFVariableName"]] = self.resolve(p["WFInput"]) if "WFInput" in p else None
                idx += 1
                continue
            if kind == "showresult":
                text = self.resolve(p["Text"])
                self.displays.append(text)
                self.events.append(("show", text))
                idx += 1
                continue
            if kind == "setclipboard":
                val = self.resolve(p["WFInput"])
                self.clipboard = val
                self.events.append(("clipboard", val))
                idx += 1
                continue
            if kind == "file.reveal":
                self.revealed.append(self.resolve(p["WFFile"]))
                idx += 1
                continue
            if kind == "previewdocument":
                self.previewed.append(self.resolve(p["WFInput"]))
                idx += 1
                continue

            val = self._exec_value_action(kind, p)
            last_value = val
            if "UUID" in p:
                self.outputs[p["UUID"]] = val
            idx += 1

    def _exec_value_action(self, kind, p):
        if kind == "documentpicker.open":
            path = p["WFGetFilePath"]
            if path not in self.files_fs and p.get("WFFileErrorIfNotFound", True):
                raise FileNotFoundError(path)
            return self.files_fs.get(path)
        if kind == "documentpicker.save":
            content, dest = self.resolve(p["WFInput"]), p.get("WFFileDestinationPath")
            self.saved_files.append({
                "path": dest,
                "content": content,
                "ask_where_to_save": p.get("WFAskWhereToSave", True),
                "overwrite": p.get("WFSaveFileOverwrite", False),
            })
            if dest:
                self.files_fs[dest] = content
            self.events.append(("save", dest or "prompt"))
            return dest or f"saved:{content}"
        if kind == "ask":
            return self.prompts.pop(0) if self.prompts else None
        if kind == "file.select":
            return self.selected_file
        if kind == "gettext":
            return self.resolve(p["WFTextActionText"])
        if kind == "text.trimwhitespace":
            return str(self.resolve(p["WFInput"]) or "").strip()
        if kind == "text.replace":
            subject = str(self.resolve(p["WFInput"]) or "")
            find = str(self.resolve(p.get("WFReplaceTextFind", "")))
            repl = str(self.resolve(p.get("WFReplaceTextReplace", "")))
            case_sensitive = p.get("WFReplaceTextCaseSensitive", True)
            if p.get("WFReplaceTextRegularExpression", False):
                flags = 0 if case_sensitive else re.IGNORECASE
                return re.sub(find, repl, subject, flags=flags)
            if case_sensitive:
                return subject.replace(find, repl)
            return re.sub(re.escape(find), lambda _: repl, subject, flags=re.IGNORECASE)
        if kind == "count":
            val = self.resolve(p["Input"])
            if val in (None, ""):
                return 0
            return len(val) if isinstance(val, list) else 1
        if kind == "downloadurl":
            method, url = p.get("WFHTTPMethod", "GET"), self.resolve(p["WFURL"])
            headers = self.resolve(p.get("WFHTTPHeaders", {})) if "WFHTTPHeaders" in p else {}
            body_type = p.get("WFHTTPBodyType")
            body = self.resolve(p["WFFormValues"]) if body_type == "Form" else (
                self.resolve(p["WFJSONValues"]) if body_type == "JSON" else None
            )
            self.requests.append((method, url, headers, body_type, body))
            return self.http_handler(method, url, headers, body)
        if kind == "getvalueforkey":
            container = self.resolve(p["WFInput"])
            return container.get(p["WFDictionaryKey"]) if isinstance(container, dict) else None
        if kind == "choosefromlist":
            items = list(self.resolve(p["WFInput"]) or [])
            return self.list_chooser(items) if self.list_chooser else (items[0] if items else None)
        if kind == "text.split":
            raw = str(self.resolve(p["text"]) or "")
            sep = "\n" if p.get("WFTextSeparator") == "New Lines" else p.get("WFTextCustomSeparator", "\n")
            return raw.split(sep) if raw else []
        if kind == "getitemfromlist":
            items = list(self.resolve(p["WFInput"]) or [])
            if not items:
                return None
            return items[-1] if p.get("WFItemSpecifier", "First Item") == "Last Item" else items[0]
        if kind == "getdevicedetails":
            return self.device_model
        raise AssertionError(f"Unhandled action kind: {kind}")

    @staticmethod
    def _find_matching_end(actions, start_idx, group_id):
        for i in range(start_idx + 1, len(actions)):
            a = actions[i]
            if a["WFWorkflowActionIdentifier"].endswith("repeat.each"):
                p = a.get("WFWorkflowActionParameters", {})
                if p.get("GroupingIdentifier") == group_id and p.get("WFControlFlowMode") == 2:
                    return i
        raise AssertionError(f"Unclosed repeat.each group {group_id}")
