#!/usr/bin/env python3
# 从自己录的官方 Claude Code 样本（订阅登录、直连官方的主请求体）生成 anthropic-sub 的资源 subscriber_extras
# （conv/anthropic/extras.go）：订阅登录才发的三个工具和 userEmail 块。内容是官方提示原文，只放进自己的配置目录，不进仓库。
#
# 用法：cc-subscriber-extras.py 交互式主请求体.json  claude-p主请求体.json  > <配置目录>/resources/<资源名>
#   资源名是选项 claude_code.subscriber_extras 的值，第 1 层默认 claude-code/2.1.331/subscriber-extras.json：
#   cc-subscriber-extras.py tui-unset/two-turn/023-v1_messages.req.body p-unset/plain/027-v1_messages.req.body \
#     > <配置目录>/resources/claude-code/2.1.331/subscriber-extras.json
# 缺这个文件时加载配置报错（报出资源名）。
import json
import re
import sys

TOOLS = ["Artifact", "SendFeedback", "ShareOnboardingGuide"]
EMAIL_HEAD = "<system-reminder>\nAs you answer the user's questions, you can use the following context:\n# userEmail"


def tools(path):
    body = json.load(open(path))
    out = []
    for t in body.get("tools") or []:
        if t.get("name") in TOOLS and "type" not in t:
            t.pop("eager_input_streaming", None)  # 网关自己加
            out.append(t)
    return out


def email_block(path):
    body = json.load(open(path))
    first = body["messages"][0]["content"][0]["text"]
    if not first.startswith(EMAIL_HEAD):
        sys.exit("第一条用户消息的第一块不是 userEmail 块：" + path)
    m = re.search(r"The user's email address is (\S+?)\. ", first)
    if not m:
        sys.exit("userEmail 块里找不到邮箱：" + path)
    return first.replace(m.group(1), "{email}")


cli, p = sys.argv[1], sys.argv[2]
json.dump({"tools": {"cli": tools(cli), "sdk-cli": tools(p)}, "user_email": email_block(p)}, sys.stdout, ensure_ascii=False, separators=(",", ":"))  # 紧凑：照官方 JSON.stringify
print()
