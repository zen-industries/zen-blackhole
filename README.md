# zen-blackhole

使用 Go 编写的 Linux 资源负载工具，参考 [flow2000/lookbusy](https://github.com/flow2000/lookbusy) 的功能独立实现。适合在 Docker 中长期保持可控的 CPU、内存和文件读写活动，支持 Linux amd64、arm64，无第三方 Go 依赖。

代码仓库：[zen-industries/zen-blackhole](https://github.com/zen-industries/zen-blackhole)。GitHub Actions 在 amd64、arm64 原生运行器上完成测试与容器验收后，将双架构镜像发布至 `ghcr.io/zen-industries/zen-blackhole`。

GHCR 镜像包当前需要登录后拉取。使用对该包有读取权限、具备 `read:packages` scope 的 GitHub token，通过标准输入登录；若管理员之后将包设为公开，则可以匿名拉取：

```sh
printf '%s' "$GHCR_TOKEN" | docker login ghcr.io -u YOUR_GITHUB_USERNAME --password-stdin
```

```sh
docker run --rm --cpus=1 --memory=128m \
  ghcr.io/zen-industries/zen-blackhole:latest --cpu=30 --duration=1m
```

## 快速运行

```sh
docker build -t zen-blackhole:local .

# 1 核额度的 30%，持有 32MiB 内存，在 /work 循环读写一个 16MiB 文件。
docker run --rm --name zen-blackhole \
  --cpus=1 --memory=256m \
  --cap-drop=ALL --security-opt=no-new-privileges:true \
  zen-blackhole:local \
  --cpu=30 --memory=32MiB \
  --disk-dir=/work --disk-size=16MiB --log-format=json
```

默认持续运行。`docker stop zen-blackhole` 会停止负载并删除本次工作文件。临时运行可加 `--duration=1m`；运行时长从资源准备完成、输出 `ready` 后开始计算。

镜像以 UID/GID `65532:65532` 运行，使用 `scratch` 基础镜像，没有 shell。`/work` 已设置为该用户可写；挂载已有 volume 或宿主目录时，需要确保该 UID 有写权限。只读根文件系统需要另外提供可写工作卷。Compose 示例已包含资源限制、只读根文件系统和工作卷：

```sh
docker compose up --build -d
docker compose logs -f
docker compose down
```

不带任何负载参数会显示用法并以状态码 2 退出。仅启用内存或磁盘不会自动启用 CPU 负载。

## 负载的含义

CPU 目标是**整个工具进程的 CPU 时间，占有效 CPU 容量的比例**。例如 `--cpus=2 --cpu=50` 代表平均消耗约 1 核，`--cpus=.5 --cpu=40` 代表约 0.2 核。有效容量取进程亲和性允许的核心数与可见 cgroup 祖先 CPU 配额中的最小值，支持小数核。它不会根据其他进程的占用补足宿主机使用率；CPU 竞争可能导致实际占用低于目标。内存和磁盘任务自身消耗的 CPU 也计入反馈，若这些任务的开销已超过 CPU 目标，工具只能停止额外计算，无法把实际消耗压到目标以下。

周期曲线使用平滑余弦变化，从 `ready` 时的最低值开始，半个周期到达最高值，一个周期回到最低值。周期与进程运行时间相关，不受时区、夏令时或墙上时钟调整影响：

```sh
docker run --rm --cpus=1 --memory=128m zen-blackhole:local \
  --cpu-mode=curve --cpu-min=10 --cpu-max=60 --cpu-period=2m \
  --duration=5m
```

内存目标是主动持有的缓冲区大小。初始化时写入每一页，随后默认每秒分批修改每页的一个字节，使页面保持活跃。进程 RSS 和容器总内存还包括 Go 运行时、线程栈、文件页缓存等，通常高于目标。受系统换页策略影响，内存持有量不等于严格锁定的物理驻留量。

磁盘负载只在指定目录中新建一个权限为 `0600` 的随机工作文件。启动时实际写入指定容量，随后按块循环写入并读回，遇到文件尾部回绕，文件不增长。默认使用普通缓冲 I/O，没有 direct I/O 或强制同步写入；缓存、文件系统和存储设备会影响真实存储活动，日志中的读写量表示文件操作字节数，不是物理设备吞吐。

## 配置

命令行参数覆盖对应环境变量。环境变量统一使用 `ZEN_` 前缀，参数名改为大写并将 `-` 替换为 `_`，如 `--disk-block-size` 对应 `ZEN_DISK_BLOCK_SIZE`。配置只在启动时读取，运行中修改参数或资源限制需重启。

| 参数 | 默认值 | 含义 |
| --- | --- | --- |
| `--cpu` | 关闭 | 固定 CPU 目标，范围 0～100 |
| `--cpu-mode` | `fixed` | `fixed` 或 `curve` |
| `--cpu-min` / `--cpu-max` | 无 | 曲线上下界，启用曲线时必须指定 |
| `--cpu-period` | 无 | 曲线周期，启用曲线时必须指定正时长 |
| `--memory` | `0` | 内存持有容量 |
| `--memory-interval` | `1s` | 遍历所有内存页的间隔，分批执行 |
| `--memory-reserve` | `auto` | 启动时额外内存余量，可指定绝对容量 |
| `--disk-dir` | 无 | 现有的可写工作目录，磁盘负载必填 |
| `--disk-size` | `0` | 工作文件容量 |
| `--disk-block-size` | `64KiB` | 每轮写入及读取的块大小，不大于文件容量 |
| `--disk-interval` | `100ms` | 每轮读写后等待的时间 |
| `--duration` | `0s` | `0` 表示持续运行，其他值必须为正时长 |
| `--log-interval` | `10s` | 状态输出间隔 |
| `--log-format` | `text` | `text` 或 `json` |
| `--version` | — | 打印版本后退出 |
| `--help` | — | 显示完整帮助 |

容量接受非负整数字节或 `B / KiB / MiB / GiB / TiB`，如 `1024`、`256MiB`；不接受含义不明确的 `MB` 或小数容量。时长使用 Go 格式，如 `100ms`、`30s`、`5m`、`1h`。固定模式的 `--cpu` 与曲线参数不能混用。

环境变量示例：

```sh
docker run --rm --cpus=.5 --memory=128m \
  -e ZEN_CPU=40 -e ZEN_MEMORY=16MiB -e ZEN_DURATION=1m \
  zen-blackhole:local
```

## 资源检查与退出

启动时读取 cgroup v1/v2、进程 CPU 亲和性和系统内存信息。优先受容器限制约束，没有相应限制时使用进程可用 CPU 和宿主机内存。可见祖先限制也参与计算；容器命名空间可能隐藏更高层的共享限制，因此系统资源竞争仍会影响效果。读取失败、权限不足或已有 cgroup 无法定位时明确报错。

内存检查要求：当前可用量至少容纳目标内存、磁盘读写缓冲区和额外余量。自动余量为 `max(32MiB, 有效内存上限 × 10%)`；可通过 `--memory-reserve` 调整，工具不会自动缩减负载目标。无容器限制时使用 `MemAvailable` 检查，并按宿主机总内存计算自动余量。磁盘先检查可用容量，初始化和运行中也会检查实际读写错误。

上述检查不是资源预留，其他进程增长、文件页缓存或限制变化仍可能造成 OOM、空间不足。默认示例显式配置 CPU 和内存上限。

- 参数错误或未指定负载：退出码 `2`。
- 资源识别、准备、运行或清理失败：停止全部任务并退出 `1`。
- 指定时长结束、`SIGTERM` 或 `SIGINT`：等待任务停止、关闭并删除本次工作文件，退出 `0`。
- `SIGKILL`、OOM 或机器崩溃无法执行清理，可能留下 `.zen-blackhole-*` 文件。程序不会自动删除其他运行实例或先前运行留下的文件。

## 日志

启动记录生效配置、有效资源额度和内存余量，准备完成后输出 `ready`，运行中输出 `status`，结束输出原因。JSON 日志每行一个对象，输出到标准输出；配置解析错误及帮助输出到标准错误。

状态字段包括 `cpu_target_percent`（当前目标）、`cpu_target_average_percent`（本采样窗口平均目标）、`cpu_actual_percent`（同窗口进程 CPU 时间占比）、`effective_cpus`、`memory_held_bytes`、`rss_bytes`、累计文件读写量和本窗口速率。启动配置对象中的时长字段使用纳秒，顶层采样和运行时长字段使用秒。即使未启用 CPU 负载，也会报告内存或磁盘任务产生的实际 CPU 消耗。

## 构建和验证

需要 Go 1.26+、Docker；验收脚本另需 Python 3，无第三方 Python 依赖。

```sh
make test           # 单元测试、race detector、go vet
make build          # bin/ 下 Linux amd64、arm64 静态可执行文件
make image          # 本机架构镜像
make acceptance     # 约 3.5 分钟的短验收
make soak           # 10 分钟有资源上限的组合验收
```

验收脚本为每个容器设置 CPU、内存上限及独立名称，结束后删除自己的容器。测试包括固定值、曲线、三类负载组合、单独内存与磁盘、环境变量优先级、无效参数、内存不足、只读目录、SIGTERM/SIGINT 和文件清理，并验证已有文件不会被修改。稳定后采样至少 30 秒，按采样窗口加权比较目标和实测 CPU，允许误差为 5 个百分点；需要 CPU 资源充足、没有明显竞争。日志和结果写入 `artifacts/`。任务失败的取消与收尾、文件读写错误、cgroup v1/v2 及祖先限制使用单元测试覆盖。

多架构构建无需在构建阶段执行目标架构程序：

```sh
docker buildx build --platform linux/amd64,linux/arm64 \
  --output type=oci,dest=artifacts/zen-blackhole.oci.tar .
```

运行测试与交叉编译结果见 [验证记录](docs/validation.md)。

## GitHub 自动构建与发布

[Docker 工作流](.github/workflows/docker.yml)在推送 `main`、推送 `v*` 标签、向 `main` 提交 PR 或手动触发时运行。amd64、arm64 两个原生运行器分别执行单元测试、race detector、vet、镜像构建和容器短验收；任何一项失败都会阻止发布，PR 仅测试。发布后再从 GHCR 按 digest 拉取镜像，在两个原生架构上分别执行组合负载冒烟测试。验收日志作为 Actions artifact 保留 7 天，10 分钟组合检查通过 `make soak` 单独执行。

发布使用 GitHub 自动提供的 `GITHUB_TOKEN`，无需配置个人访问令牌。镜像标签为：

- `latest`：`main` 上通过检查的构建。
- `sha-<完整提交 SHA>`：固定到具体代码版本。
- `v*`：推送 Git 标签时提供同名镜像标签。

工作流可在 [Actions 页面](https://github.com/zen-industries/zen-blackhole/actions/workflows/docker.yml)手动重跑，发布步骤摘要记录镜像 digest。固定部署版本时建议使用 SHA 标签或 digest。

## 设计与来源

[设计方案](docs/design.md)、[术语表](GLOSSARY.md)、[CPU 目标口径](docs/adr/0001-cpu-target-relative-to-effective-capacity.md)。本项目参考上游能力，自行实现 Go 版本，未复制或逐段翻译上游 C 源码；上游使用 GPL-2.0-or-later，源码及相关来源链接保留在设计文档中。
