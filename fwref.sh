#!/bin/sh
# 用一份“全部参数存档”生成 fw/ref_params.json（固件页同步参数用的参考值），然后 ./build.sh。
# 用法：./fwref.sh tygcs_data/param_backups/sys1_all_xxx.json "备注"
set -e
cd "$(dirname "$0")"
[ -f "$1" ] || { echo "用法: $0 参数存档.json [备注]"; exit 1; }
python3 - "$1" "$2" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
d["note"] = sys.argv[2] if len(sys.argv) > 2 else ""
json.dump(d, open("fw/ref_params.json", "w"), ensure_ascii=False, indent=1)
print("fw/ref_params.json:", len(d["params"]), "项，", d.get("time"))
PY
