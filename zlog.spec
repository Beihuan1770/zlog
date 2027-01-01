%global debug_package %{nil}

Name:           zlog
Version:        0.1.4
Release:        1
Summary:        中文终端日志查看工具

License:        Proprietary
URL:            https://github.com/Beihuan1770/zlog
Source0:        zlog-linux-amd64
Source1:        config.example.yaml
Source2:        README.md

BuildArch:      x86_64

%description
zlog —— 中文终端日志查看工具。配置文件登记日志路径（通配符自动发现），
启动选日志；实时跟随、暂停翻页、时间跳转、关键词筛选与高亮、
全文件搜索命中跳转、多行堆栈聚合；大日志分块读取不占内存。
单文件静态二进制，全中文交互。

%prep
# 无源码包：二进制已在本机交叉编译好

%build
# 无需构建

%install
install -Dm0755 %{SOURCE0} %{buildroot}%{_bindir}/zlog
install -Dm0644 %{SOURCE1} %{buildroot}/etc/zlog/config.yaml
install -Dm0644 %{SOURCE2} %{buildroot}%{_docdir}/zlog/README.md

%files
%{_bindir}/zlog
%config(noreplace) /etc/zlog/config.yaml
%{_docdir}/zlog/README.md

%changelog
* Fri Jan 01 2027 zlog <root@localhost> - 0.1.4-1
- 修复方括号时间戳（[2027-01-01 22:00:00]）无法按时间跳转的问题
- 时间跳转失败提示区分「时间格式不支持」与「该时间之后没有日志」

* Fri Jan 01 2027 zlog <root@localhost> - 0.1.3-1
- 多行堆栈聚合：配置 multiline 开启后，非时间戳开头的续行并入上一条逻辑记录
- 列表页每 2 秒自动发现新日志文件；R 键热重载配置

* Fri Jan 01 2027 zlog <root@localhost> - 0.1.2-1
- 全文件搜索 n/N 命中跳转 + 筛选范围提示
- syslog / nginx 时间戳支持
- --once 装饰信息走 stderr，可进管道；新增 --follow 流式输出
- 暂停翻页时日志轮转/突增不再丢失视口

* Fri Jan 01 2027 zlog <root@localhost> - 0.1.1-1
- 列表页按配置项目录分组显示（树形 + 组间空行）

* Wed Dec 31 2026 zlog <root@localhost> - 0.1.0-1
- 首个版本
