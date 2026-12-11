编译时放进程序里的固件和参考参数（不进 git，见 .gitignore）：
- `firmware.px4`：「固件」页“刷写内置固件”用的固件
- `ref_params.json`：「固件」页“同步参数”的参考参数（作者飞机的全部参数，tygcs 的“全部参数存档”格式）
用 `./fwref.sh` 从当前连着的飞控生成 ref_params.json；把要发布的 .px4 复制成 fw/firmware.px4。
