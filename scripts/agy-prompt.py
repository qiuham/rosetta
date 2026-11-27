#!/usr/bin/env python3
# 从自己录的官方 agy 样本生成 antigravity 转换器的资源 agy.prompt（conv/antigravity/agy.go 的 prompt）：agy 的系统提示、
# 用户消息里的两段（本地时间、选了哪个模型）、agy -p 新回合的重启消息、起标题的提示。内容是官方提示原文，只放进自己的
# 配置目录，不进仓库。
#
# 用法：agy-prompt.py 第一轮主请求体  -p两轮第二轮的主请求体  起标题请求体  > <配置目录>/resources/<资源名>
#   资源名是选项 agy.prompt 的值，第 1 层默认 agy/1.5.18/prompt.json：
#   agy-prompt.py p-unset/plain/023-v1internal:streamGenerateContent.req.body \
#     p-unset/two-turn/run-2/020-v1internal:streamGenerateContent.req.body \
#     tui-unset/two-turn/026-v1internal:streamGenerateContent.req.body > <配置目录>/resources/agy/1.5.18/prompt.json
# 缺这个文件时加载配置报错（报出资源名）。
#
# 随会话变的值换成占位（网关按官方的算法或客户端给的值填）：
#   系统提示：工作目录 → {{workspace}}，HOME → {{home}}，对话编号（labels.cascade_id）→ {{conversation_id}}
#   本地时间 → {{time}}；模型的显示名 → {{model}}；重启消息的 UTC 时间 → {{timestamp}}
# 客户端没给工作目录时用的 workspace、home 写中性的值（不是录样本那台机器的）。
import json
import re
import sys


def load(path):
    return json.load(open(path, encoding="utf-8"))


def between(text, tag):
    m = re.search("<" + tag + ">\n(.*?)\n</" + tag + ">", text, re.S)
    if not m:
        sys.exit("找不到 " + tag)
    return m.group(1)


def sub_once(pattern, repl, text, what):
    out, n = re.subn(pattern, repl, text, count=1)
    if n != 1:
        sys.exit("找不到" + what)
    return out


main, run2, title = load(sys.argv[1]), load(sys.argv[2]), load(sys.argv[3])

system = main["request"]["systemInstruction"]["parts"][0]["text"]
if "{{" in system:
    sys.exit("系统提示里本来就有 {{，占位写法要换")
conv = main["request"]["labels"]["cascade_id"]
ws = re.search(r"^Command Working Directory: (.+)$", system, re.M)
home = re.search(r"^App Data Directory: (.+)/\.gemini/antigravity-cli$", system, re.M)
if not (ws and home):
    sys.exit("系统提示里找不到工作目录或 App Data 目录")
for value, hole in sorted([(ws.group(1), "{{workspace}}"), (home.group(1), "{{home}}")], key=lambda x: -len(x[0])):
    system = system.replace(value, hole)
system = system.replace(conv, "{{conversation_id}}")

first = main["request"]["contents"][0]["parts"][0]["text"]
metadata = sub_once(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(Z|[+-]\d\d:\d\d)", "{{time}}", between(first, "ADDITIONAL_METADATA"), "本地时间")
settings = sub_once(r"(?<=from None to )(.+?)(?=\. )", "{{model}}", between(first, "USER_SETTINGS_CHANGE"), "模型的显示名")

restart = run2["request"]["contents"][-1]["parts"][0]["text"]
if "<SYSTEM_MESSAGE>" not in restart:
    sys.exit("第二个参数的最后一条不是重启消息")
restart = sub_once(r"(?<=timestamp=)\S+", "{{timestamp}}", restart, "重启消息的时间")

title_text = title["request"]["systemInstruction"]["parts"][0]["text"]

json.dump({"system": system, "metadata": metadata, "settings_change": settings, "system_message": restart,
           "title": title_text, "workspace": "/home/user/project", "home": "/home/user"},
          sys.stdout, ensure_ascii=False, indent=1)
