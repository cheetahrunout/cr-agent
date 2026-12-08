# usage: bash run.sh LABEL llama | bash run.sh LABEL strata CONFIG [server args...]
LABEL=$1; KIND=$2; shift 2
W='C:\Users\Admin\Desktop\AI\strata-trial'
Q=/c/Users/Admin/Desktop/AI/strata-trial/quality
source /c/Users/Admin/Desktop/AI/strata-trial/probe/senv.sh
KEY=benchkey
if [ "$KIND" = strata ]; then
  CFG=$1; shift; PORT=8097
  ( cd /c/Users/Admin/Desktop/AI/strata-trial/home && exec "$PY" "C:/Users/Admin/Desktop/AI/strata-trial/control/serve/server.py" --engine strata --config "C:/Users/Admin/Desktop/AI/strata-trial/sandbox/$CFG.json" --port $PORT --host 127.0.0.1 --offline "$@" > $Q/serve-$LABEL.log 2>&1 ) &
else
  PORT=8098
  ( cd /c/Users/Admin/Desktop/AI/engine/b13056 && exec ./llama-server.exe -m 'C:\Users\Admin\.cache\huggingface\hub\models--unsloth--Qwen4-35B-A3B-GGUF\snapshots\85a51187d937d87d799be9a10fa30732ee31432c\UD-Q4_K_XL\Qwen4-35B-A3B-UD-Q4_K_XL-00001-of-00002.gguf' \
      --host 127.0.0.1 --port $PORT --api-key $KEY --jinja --no-webui --fit off -c 32768 -t 8 -fa on -np 1 -no-kvu > $Q/serve-$LABEL.log 2>&1 ) &
fi
for i in $(seq 1 1200); do
  python -I -c "
import http.client,sys,json
try:
    c=http.client.HTTPConnection('127.0.0.1',$PORT,timeout=2); c.request('GET','/health'); r=c.getresponse(); d=r.read()
    sys.exit(0 if r.status==200 and (b'loaded' not in d or json.loads(d).get('loaded') is True) else 1)
except Exception: sys.exit(1)
" 2>/dev/null && break; sleep 0.5; done
echo "vram MiB: $(nvidia-smi --query-gpu=memory.used --format=csv,noheader,nounits)"
( cd $Q && unset HOME USERPROFILE APPDATA LOCALAPPDATA TEMP TMP; TEMP='C:\Users\Admin\AppData\Local\Temp' TMP='C:\Users\Admin\AppData\Local\Temp' python -I ${QSCRIPT:-quality.py} http://127.0.0.1:$PORT $KEY $LABEL )
taskkill //F //T //IM strata-q4-lite.exe > /dev/null 2>&1
taskkill //F //IM llama-server.exe > /dev/null 2>&1
powershell -NoProfile -Command "Get-CimInstance Win32_Process -Filter \"Name='python.exe'\" | Where-Object { \$_.CommandLine -like '*strata-trial*server.py*' } | ForEach-Object { Stop-Process -Id \$_.ProcessId -Force }"
sleep 4; echo "vram after stop: $(nvidia-smi --query-gpu=memory.used --format=csv,noheader,nounits)"
