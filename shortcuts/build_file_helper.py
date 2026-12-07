"""Build HomeAgent文件助手 with pinned Cherri v2.3.0, normalize file form fields, audit, and optionally Apple-sign."""
import argparse
import plistlib
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_CHERRI_PROJECT = ROOT.parent / "cherri-shortcuts"


def patch_file_form_fields(workflow):
    """Upgrade multipart `file` form fields from Cherri text tokens to Apple WFItemType 5 file attachments."""
    patched_count = 0
    for action in workflow.get("WFWorkflowActions", []):
        if action.get("WFWorkflowActionIdentifier") != "is.workflow.actions.downloadurl":
            continue
        params = action.get("WFWorkflowActionParameters", {})
        if params.get("WFHTTPBodyType") != "Form":
            continue
        items = params.get("WFFormValues", {}).get("Value", {}).get("WFDictionaryFieldValueItems", [])
        for item in items:
            key = item.get("WFKey", {}).get("Value", {}).get("string")
            if key != "file":
                continue
            token_value = item.get("WFValue", {}).get("Value", {})
            attachments = token_value.get("attachmentsByRange", {})
            if token_value.get("string") != "\ufffc" or len(attachments) != 1 or "{0, 1}" not in attachments:
                raise ValueError("Unexpected form file token structure")
            attachment = attachments["{0, 1}"]
            item["WFItemType"] = 5
            item["WFValue"] = {
                "Value": {
                    "Value": attachment,
                    "WFSerializationType": "WFTextTokenAttachment",
                },
                "WFSerializationType": "WFTokenAttachmentParameterState",
            }
            patched_count += 1
    if patched_count != 2:
        raise ValueError(f"Expected 2 file form fields to patch, found {patched_count}")
    return workflow


def build(source, output, sign=False, cherri_project=DEFAULT_CHERRI_PROJECT):
    """Compile via cherri-shortcuts, normalize file form attachments, re-audit with Apple WorkflowKit, and optionally sign."""
    source, output = Path(source).resolve(), Path(output).resolve()
    cherri_project = Path(cherri_project).resolve()
    if output.suffix != (".shortcut" if sign else ".plist"):
        raise ValueError("Signed output needs .shortcut; unsigned output needs .plist")
    with tempfile.TemporaryDirectory(prefix="homeagent-shortcut-") as temporary:
        temp_dir = Path(temporary)
        compiled_plist = temp_dir / "compiled.plist"
        subprocess.run([sys.executable, str(cherri_project / "build.py"), str(source), "--output", str(compiled_plist)], check=True)
        workflow = patch_file_form_fields(plistlib.loads(compiled_plist.read_bytes()))
        patched_shortcut = temp_dir / "patched.shortcut"
        patched_shortcut.write_bytes(plistlib.dumps(workflow, fmt=plistlib.FMT_BINARY))
        subprocess.run(["/usr/bin/swift", str(cherri_project / "scripts/native_parameters.swift"), str(patched_shortcut)], check=True)
        if sign:
            signed_path = temp_dir / "signed.shortcut"
            subprocess.run(["/usr/bin/shortcuts", "sign", "--mode", "anyone", "--input", str(patched_shortcut), "--output", str(signed_path)], check=True)
            data = signed_path.read_bytes()
            if not data.startswith(b"AEA1"):
                raise ValueError("Apple signing returned an invalid container")
        else:
            data = plistlib.dumps(workflow, fmt=plistlib.FMT_XML, sort_keys=True)
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_bytes(data)
    return output


def main(argv=None):
    parser = argparse.ArgumentParser(description="Build HomeAgent文件助手 shortcut")
    parser.add_argument("source", type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--cherri-project", type=Path, default=DEFAULT_CHERRI_PROJECT)
    parser.add_argument("--sign", action="store_true")
    args = parser.parse_args(argv)
    print(build(args.source, args.output, args.sign, args.cherri_project))


if __name__ == "__main__":
    main()
