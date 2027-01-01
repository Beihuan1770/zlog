# zlog

中文终端日志查看工具：配置文件登记日志路径（通配符自动发现，列表按目录分组），启动选日志；实时跟随、暂停翻页、时间跳转、关键词筛选（and 包含 / not 排除）与全文件命中跳转（n/N）、多行堆栈聚合、鼠标滚轮；长行自动折行；大日志分块读取不占内存；支持 `--follow` 流式输出接管道。

## 安装

**RPM 系（BCLinux / openEuler / CentOS）**

```bash
wget https://github.com/Beihuan1770/zlog/raw/v0.1.4/zlog-0.1.4-1.x86_64.rpm
rpm -ivh zlog-0.1.4-1.x86_64.rpm
```

**Debian 系（Ubuntu / Debian）**

```bash
wget https://github.com/Beihuan1770/zlog/raw/v0.1.4/zlog_0.1.4-1_amd64.deb
apt install ./zlog_0.1.4-1_amd64.deb
```

非 root 用户请在命令前加 `sudo`。

## 升级 / 卸载

直接覆盖升级，无需先卸载（用 `rpm -Uvh` 或 `apt install` 装新包即可）：

```bash
rpm -e zlog        # RPM 系卸载
sudo dpkg -r zlog  # Debian 系卸载
```

## 配置

`/etc/zlog/config.yaml`（也可放 `~/.config/zlog/config.yaml`，或 `zlog -c 路径`）：

```yaml
logs:
  # 第一个目录：自动发现所有 .log
  - glob: /data/projects/drone_logs/*.log

  # 第二个目录：同样通配
  # - glob: /data/projects/other_logs/*.log

  # 也可以单独指定某个文件，并起个中文名便于列表和命令行直达
  # - name: nginx错误
  #   path: /var/log/nginx/error.log

# 可选：行首时间戳格式（默认自动识别）
# time_format: "2006-01-02 15:04:05.000"
max_buffer_lines: 5000
read_chunk_kb: 256

# 可选：多行堆栈聚合（Java 异常 / Python traceback 的续行并入上一条记录）
# multiline: true
# 单条日志可单独覆盖：- name: xxx  path: /x.log  multiline: false
```

## 使用

```bash
zlog                         # 进入日志列表页（配置里登记的所有日志）
zlog 飞控服务                # 按名称直达某个日志
zlog /path/to/app.log        # 临时打开某个文件
zlog --once 名称 --lines 20  # 输出末尾 20 行纯文本后退出（测试/脚本用）
zlog --once 名称 --grep 'error and timeout not debug'   # 只输出匹配行
zlog --once 名称 --at '14:00'                            # 从指定时间开始
zlog --follow 名称 --grep error  # 持续输出新增匹配行（类似 tail -f | grep，可进管道）
zlog --version               # 显示版本号
```

### 快捷键

| 按键 | 作用 |
|:--|:--|
| `空格` | 跟随 ⇄ 暂停（暂停后画面定住可翻页，再按恢复最新） |
| `↑` `↓` / `PgUp` `PgDn` | 上一行 / 下一行 / 翻页（翻到顶自动补读更早日志） |
| `/` | 筛选：只显示包含这些词的行（类似 `tail -f xx \| grep xx`），`and` 包含，`not` 排除；作用于已缓冲行，信息行有范围提示 |
| `n` / `N` | 全文件搜索：跳到下一个 / 上一个命中，显示命中序号与总数 |
| `f` | 筛选（默认） ⇄ 高亮（显示全部行，命中词着色） |
| `c` | 清除筛选与高亮 |
| `t` | 按时间跳转：`14:00` 或 `2026-12-31 14:00:00` |
| `Home` / `G` | 跳到顶部 / 跳到最新并恢复跟随 |
| `b` | 返回日志列表 |
| `R` | 重载配置文件（列表页与查看页通用） |
| `?` | 帮助 |
| `q` | 退出 |

鼠标滚轮上下翻看（跟随中向上滚自动暂停）；开启鼠标上报后拖选复制用 `Shift`+拖动。

说明：只读工具，不修改日志文件；大日志分块读取 + 环形缓冲（默认 5000 行 / 256KB 块），内存恒定；自动检测日志轮转/重置并重载。日志列表每 2 秒自动重新扫描配置，新产生的日志文件会自动出现；按 `R` 可立即重载配置。
