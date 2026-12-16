#!/usr/bin/env bash
# filecenter 端到端回归脚本（需求验收 §8）
# 用法: bash scripts/e2e.sh   （在 Git Bash 中运行）
set -u
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL="*"   # 防止 Git Bash 把 /path 参数转成 Windows 路径
cd "$(dirname "$0")/.."

PORT=18080
BASE=http://127.0.0.1:$PORT
TOKEN=test-token-123
# 工作目录用 Windows 风格路径（pwd -W），原生程序与 bash 都能直接使用
BASEDIR=$(pwd -W 2>/dev/null || pwd)
WORK="$BASEDIR/.e2e-work/$$"
ROOT="$WORK/root"
OUT="$WORK/out"
mkdir -p "$ROOT" "$OUT"
ROOTW=$(cygpath -w "$ROOT")

FAIL=0
ok()   { echo "  PASS  $1"; }
bad()  { echo "  FAIL  $1"; FAIL=1; }

cleanup() { [ -n "${SRV:-}" ] && kill $SRV 2>/dev/null; [ -n "${SRV2:-}" ] && kill $SRV2 2>/dev/null; [ -n "${GUIP:-}" ] && kill $GUIP 2>/dev/null; }
trap cleanup EXIT

echo "== 构建 =="
go build -o "$WORK/fc.exe" . || { echo "构建失败"; exit 1; }
export FILECENTER_SERVER=$BASE FILECENTER_TOKEN=$TOKEN
FC="$WORK/fc.exe"

cat > "$WORK/fc.toml" <<EOF
listen = "127.0.0.1:$PORT"
root = "$ROOTW"
token = "$TOKEN"
EOF

echo "== 启动服务端 =="
"$WORK/fc.exe" serve -c "$WORK/fc.toml" > "$WORK/serve.log" 2>&1 &
SRV=$!
for i in $(seq 1 30); do
  sleep 0.3
  curl.exe -s -m 2 "$BASE/healthz" >/dev/null 2>&1 && break
done

echo "== healthz =="
curl.exe -s "$BASE/healthz" | grep -q '"ok":true' && ok healthz || bad healthz

echo "== 认证 =="
FILECENTER_TOKEN=wrong "$WORK/fc.exe" ping >/dev/null 2>&1
[ $? -eq 2 ] && ok "错口令退出码=2" || bad "错口令退出码!=2"
$FC ping >/dev/null 2>&1 && ok "正确口令 ping" || bad "正确口令 ping"

echo "== stdin 管道 push / stdout pull =="
printf 'hello-filecenter' | $FC push -q - /hello.txt && ok "push stdin" || bad "push stdin"
[ "$($FC pull /hello.txt -)" = "hello-filecenter" ] && ok "pull stdout 内容一致" || bad "pull stdout 内容不一致"

echo "== 大文件 MD5 往返 (8MB) =="
head -c 8388608 /dev/urandom > "$OUT/big.bin"
M1=$(md5sum "$OUT/big.bin" | cut -d' ' -f1)
$FC push -q "$OUT/big.bin" /big.bin
$FC pull -q /big.bin "$OUT/big.down"
M2=$(md5sum "$OUT/big.down" | cut -d' ' -f1)
[ "$M1" = "$M2" ] && ok "MD5 一致 $M1" || bad "MD5 不一致 $M1 vs $M2"

echo "== 递归 push/pull =="
mkdir -p "$OUT/tree/sub"
echo A > "$OUT/tree/a.txt"; echo B > "$OUT/tree/sub/b.txt"
$FC push -r -q "$OUT/tree" /tree
$FC pull -r -q /tree "$OUT/back"
diff -r "$OUT/tree" "$OUT/back" >/dev/null && ok "递归往返一致" || bad "递归往返不一致"

echo "== 增量跳过 =="
SKIP=$($FC push -r "$OUT/tree" /tree 2>&1 | grep -c "跳过")
[ "$SKIP" -ge 2 ] && ok "二次 push 增量跳过($SKIP)" || bad "二次 push 未增量跳过"

echo "== 右键菜单内部命令 __send（自动建父目录 + 文件 + 文件夹）=="
# 故意不预建目标目录，验证右键发送能自动逐级创建（修复“父目录不存在”）
SEND_TO=/upload/auto/nested
echo "SEND-ME" > "$OUT/send.txt"
mkdir -p "$OUT/send-dir/sub"; echo D1 > "$OUT/send-dir/one.txt"; echo D2 > "$OUT/send-dir/sub/two.txt"
$FC __send --remote $SEND_TO "$OUT/send.txt" "$OUT/send-dir" && ok "__send 退出码=0（父目录自动创建）" || bad "__send 失败"
[ "$($FC pull $SEND_TO/send.txt -)" = "SEND-ME" ] && ok "__send 文件原样上传" || bad "__send 文件内容不一致"
$FC pull -r -q $SEND_TO/send-dir "$OUT/send-back" \
  && diff -r "$OUT/send-dir" "$OUT/send-back" >/dev/null \
  && ok "__send 文件夹递归且保留名称" || bad "__send 文件夹往返不一致"
# 目录已存在时重复发送也必须成功（MKCOL 405 幂等）
$FC __send --remote $SEND_TO "$OUT/send.txt" && ok "__send 重复发送幂等" || bad "__send 重复发送失败"

echo "== ls / stat / mv =="
$FC ls / | grep -q "big.bin" && ok ls || bad ls
$FC stat /big.bin | grep -q '"size": 8388608' && ok stat || bad stat
$FC mv -f /hello.txt /hi.txt && ok mv || bad mv

echo "== DELETE（经 WebDAV 动词）=="
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u filecenter:$TOKEN -X DELETE "$BASE/dav/hi.txt")
[ "$code" = "204" ] && ok "DELETE=204" || bad "DELETE=$code"

echo "== 目录锁死逃逸攻击（响应码必须非 200，且不得泄出根外内容）=="
echo "TOP-SECRET" > "$WORK/outside-secret.txt"
for p in "/../outside-secret.txt" "/%2e%2e/outside-secret.txt" "/..%2foutside-secret.txt" \
         "/%252e%252e/outside-secret.txt" "/C:/outside-secret.txt" "/....//outside-secret.txt"; do
  code=$(curl.exe -s -o "$WORK/atk.out" -w "%{http_code}" -u filecenter:$TOKEN "$BASE/dav$p")
  body=$(cat "$WORK/atk.out" 2>/dev/null)
  if [ "$code" != "200" ] && ! echo "$body" | grep -q TOP-SECRET; then
    ok "拦截 $p -> $code"
  else
    bad "逃逸! $p -> $code"
  fi
done

echo "== WebUI / API =="
code=$(curl.exe -s -o /dev/null -w "%{http_code}" "$BASE/")
[ "$code" = "200" ] && ok "WebUI 首页" || bad "WebUI 首页=$code"
curl.exe -s -X POST -d "token=$TOKEN" -c "$WORK/ck" -o /dev/null "$BASE/login"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -b "$WORK/ck" "$BASE/api/status")
[ "$code" = "200" ] && ok "登录+状态接口" || bad "登录+状态接口=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" "$BASE/api/status")
[ "$code" = "401" ] && ok "未登录 status=401" || bad "未登录 status=$code"
# WebUI 等价流：cookie 会话 + 单次编码的中文/空格文件名（回归：双重编码 404 / 根目录 // 上传失败）
printf 'ui-cn-test' > "$WORK/ui 中文.txt"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -b "$WORK/ck" -T "$WORK/ui 中文.txt" "$BASE/dav/$(printf '%s' 'ui 中文.txt' | sed 's/ /%20/g; s/\xe4\xb8\xad/%E4%B8%AD/; s/\xe6\x96\x87/%E6%96%87/; s/\xe4\xbb\xb6/%E4%BB%B6/')")
[ "$code" = "201" ] && ok "cookie+中文名 PUT=201" || bad "cookie+中文名 PUT=$code"
got=$(curl.exe -s -b "$WORK/ck" "$BASE/dav/$(printf '%s' 'ui 中文.txt' | sed 's/ /%20/g; s/\xe4\xb8\xad/%E4%B8%AD/; s/\xe6\x96\x87/%E6%96%87/; s/\xe4\xbb\xb6/%E4%BB%B6/')")
[ "$got" = "ui-cn-test" ] && ok "中文名 GET 一致" || bad "中文名 GET 失败"

echo "== 错误路径退出码 =="
$FC stat /nope.bin >/dev/null 2>&1
[ $? -eq 3 ] && ok "不存在路径退出码=3" || bad "不存在路径退出码!=3"
$FC mkdir /nodir/deep >/dev/null 2>&1
[ $? -ne 0 ] && ok "mkdir 缺父目录报错(不吞 409)" || bad "mkdir 缺父目录应报错"
$FC mkdir /nodir/deep -p >/dev/null 2>&1 && $FC ls /nodir | grep -q "deep/" && ok "mkdir -p 递归创建" || bad "mkdir -p"

echo "== 多共享目录 root.<别名> =="
PORT2=18081
BASE2=http://127.0.0.1:$PORT2
RA="$WORK/ra"; RB="$WORK/rb"; mkdir -p "$RA" "$RB"
cat > "$WORK/fc2.toml" <<EOF
listen = "127.0.0.1:$PORT2"
root.a = "$RA"
root.b = "$RB"
token = "$TOKEN"
EOF
"$WORK/fc.exe" serve -c "$WORK/fc2.toml" > "$WORK/serve2.log" 2>&1 &
SRV2=$!
for i in $(seq 1 30); do sleep 0.3; curl.exe -s -m 2 "$BASE2/healthz" >/dev/null 2>&1 && break; done
body=$(curl.exe -s -u filecenter:$TOKEN -X PROPFIND -H "Depth: 1" "$BASE2/dav/")
echo "$body" | grep -q "a/" && echo "$body" | grep -q "b/" && ok "虚拟根列出别名" || bad "虚拟根列表"
echo hi > "$WORK/fa.txt"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u filecenter:$TOKEN -T "$WORK/fa.txt" "$BASE2/dav/a/x.txt")
[ "$code" = "201" ] && ok "PUT /a/x.txt=201" || bad "PUT 别名目录=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u filecenter:$TOKEN "$BASE2/dav/c/x.txt")
[ "$code" = "404" ] && ok "未知别名=404" || bad "未知别名=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u filecenter:$TOKEN -X DELETE "$BASE2/dav/a")
[ "$code" = "405" ] && ok "删除共享目录被拒=405" || bad "删除别名=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u filecenter:$TOKEN -X MOVE -H "Destination: $BASE2/dav/b/x.txt" "$BASE2/dav/a/x.txt")
[ "$code" = "409" ] && ok "跨根 MOVE 拒绝=409" || bad "跨根 MOVE=$code"
[ -f "$RA/x.txt" ] && ok "跨根拒绝后源文件仍在" || bad "源文件丢失"

echo "== client.yaml 站点 =="
mkdir -p "$WORK/cwd"
cat > "$WORK/cwd/client.yaml" <<EOF
default_site: main
site.main.server: "$BASE2"
site.main.token: "$TOKEN"
site.dead.server: "http://127.0.0.1:1"
site.dead.token: "$TOKEN"
EOF
(cd "$WORK/cwd" && unset FILECENTER_SERVER FILECENTER_TOKEN; "$WORK/fc.exe" ls /a) | grep -q "x.txt" && ok "默认站点自动连接" || bad "默认站点"
(cd "$WORK/cwd" && unset FILECENTER_SERVER FILECENTER_TOKEN; "$WORK/fc.exe" ping -s main >/dev/null 2>&1) && ok "-s main 连通" || bad "-s main"
(cd "$WORK/cwd" && unset FILECENTER_SERVER FILECENTER_TOKEN; "$WORK/fc.exe" ping -s nope >/dev/null 2>&1)
[ $? -eq 1 ] && ok "-s 未知站点报错" || bad "-s 未知站点"
(cd "$WORK/cwd" && export FILECENTER_SERVER=http://127.0.0.1:1 FILECENTER_TOKEN=$TOKEN; "$WORK/fc.exe" ping -s main >/dev/null 2>&1) && ok "-s 优先于环境变量" || bad "-s 与环境变量优先级"

echo "== 用户权限 =="
curl.exe -s -X POST -d "token=$TOKEN" -c "$WORK/ck2" -o /dev/null "$BASE2/login"
curl.exe -s -b "$WORK/ck2" -H "Content-Type: application/json" -d '{"name":"bob","pass":"bobpw","rw":true,"roots":["a"]}' "$BASE2/api/users" | grep -q '"ok":true' && ok "API 创建用户" || bad "API 创建用户"
curl.exe -s -b "$WORK/ck2" -H "Content-Type:application/json" -d '{"name":"guest","pass":"guestpw","rw":false,"roots":[]}' "$BASE2/api/users" | grep -q '"ok":true' && ok "API 创建只读用户" || bad "创建只读用户"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u guest:guestpw "$BASE2/api/users")
[ "$code" = "403" ] && ok "非管理员禁查用户表" || bad "用户表权限=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u bob:bobpw -T "$WORK/fa.txt" "$BASE2/dav/a/b1.txt")
[ "$code" = "201" ] && ok "bob 白名单目录可写" || bad "bob 写白名单=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u bob:bobpw -T "$WORK/fa.txt" "$BASE2/dav/b/x.txt")
[ "$code" = "403" ] && ok "bob 越界目录 403" || bad "bob 越界=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u bob:bobpw -X PROPFIND -H "Depth: 1" "$BASE2/dav/b")
[ "$code" = "403" ] && ok "bob 列越界目录 403" || bad "bob 列越界=$code"
vroot=$(curl.exe -s -u bob:bobpw -X PROPFIND -H "Depth: 1" "$BASE2/dav/")
echo "$vroot" | grep -q "a/" && ! echo "$vroot" | grep -q "b/" && ok "虚拟根按权限过滤" || bad "虚拟根过滤"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u guest:guestpw -T "$WORK/fa.txt" "$BASE2/dav/a/y.txt")
[ "$code" = "403" ] && ok "只读用户 PUT 403" || bad "只读 PUT=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u guest:guestpw "$BASE2/dav/a/b1.txt")
[ "$code" = "200" ] && ok "只读用户 GET 200" || bad "只读 GET=$code"
grep -q "bob" "$WORK/users.yaml" && ok "users.yaml 落盘持久" || bad "users.yaml 未持久化"
$WORK/fc.exe ls /a --server "$BASE2" --user bob --token bobpw | grep -q "b1.txt" && ok "CLI --user 认证" || bad "CLI --user"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u bob:wrong "$BASE2/dav/a")
[ "$code" = "401" ] && ok "用户错密码 401" || bad "错密码=$code"
curl.exe -s -b "$WORK/ck2" -H "Content-Type:application/json" -d '{"name":"guest"}' -X POST "$BASE2/api/users/delete" >/dev/null
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -u guest:guestpw "$BASE2/dav/a")
[ "$code" = "401" ] && ok "删除用户后失效" || bad "删除用户=$code"

echo "== gui 可视化客户端 =="
GP=18094
GURL="http://127.0.0.1:$GP"
"$WORK/fc.exe" gui --server "$BASE" --token "$TOKEN" --port $GP --no-browser > "$WORK/gui.log" 2>&1 &
GUIP=$!
for i in $(seq 1 30); do sleep 0.3; curl.exe -s -m 2 "$GURL/api/local/sites" >/dev/null 2>&1 && break; done
code=$(curl.exe -s -o /dev/null -w "%{http_code}" "$GURL/")
[ "$code" = "200" ] && ok "gui 页面 200" || bad "gui 页面=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -X PROPFIND -H "Depth: 1" "$GURL/proxy/")
[ "$code" = "207" ] && ok "代理认证注入 PROPFIND=207" || bad "代理 PROPFIND=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -T "$WORK/fa.txt" "$GURL/proxy/gui.txt")
[ "$code" = "201" ] && ok "代理 PUT=201" || bad "代理 PUT=$code"
curl.exe -s "$GURL/proxy/gui.txt" | grep -q "hi" && ok "代理 GET 内容一致" || bad "代理 GET"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" -X MOVE -H "Destination: $GURL/proxy/gui2.txt" -H "Overwrite: F" "$GURL/proxy/gui.txt")
[ "$code" = "201" ] && ok "代理 MOVE(Destination 重写)=201" || bad "代理 MOVE=$code"
code=$(curl.exe -s -o /dev/null -w "%{http_code}" "$GURL/proxy/gui.txt")
[ "$code" = "404" ] && ok "移动后原路径 404" || bad "移动后=$code"

echo
echo "== serve.log 尾部 =="
tail -5 "$WORK/serve.log"

if [ "$FAIL" = "0" ]; then echo "=== 全部通过 ==="; else echo "=== 存在失败项 ==="; exit 1; fi
