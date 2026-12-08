# Quality check: the same questions to two servers that speak the OpenAI chat API. Usage:
#   python -I quality.py http://127.0.0.1:PORT KEY LABEL
# Writes results-LABEL.json. Temperature 0, thinking off on both, one question at a time.
import http.client, json, random, re, subprocess, sys, tempfile, time, os, urllib.parse

BASE, KEY, LABEL = sys.argv[1], sys.argv[2], sys.argv[3]
U = urllib.parse.urlparse(BASE)
ANS = "Think briefly if you need to, then end with one last line of the form 'ANSWER: <answer>' and nothing after it."

def chat(messages, max_tokens=700, tools=None):
    body = {"model": "m", "messages": messages, "temperature": 0, "max_tokens": max_tokens, "stream": False,
            "chat_template_kwargs": {"enable_thinking": False}}
    if tools: body["tools"] = tools
    c = http.client.HTTPConnection(U.hostname, U.port, timeout=600)
    t = time.time()
    c.request("POST", "/v1/chat/completions", json.dumps(body), {"Content-Type": "application/json", "Authorization": "Bearer " + KEY})
    r = c.getresponse(); d = json.loads(r.read()); dt = time.time() - t
    if r.status != 200: return {"error": d, "status": r.status, "s": dt}
    m = d["choices"][0]["message"]
    return {"text": m.get("content") or "", "tool_calls": m.get("tool_calls"), "finish": d["choices"][0].get("finish_reason"),
            "reasoning": bool(m.get("reasoning_content")), "tokens": (d.get("usage") or {}).get("completion_tokens"), "s": round(dt, 2)}

def answer_of(text):
    m = re.findall(r"ANSWER:\s*(.+)", text)
    return m[-1].strip().strip("*`. ") if m else ""

def norm(s): return re.sub(r"[\s,]+", "", s.lower())

def exact(*accept):
    acc = [norm(a) for a in accept]
    return lambda r: norm(answer_of(r["text"])) in acc

def contains_all(*words):
    return lambda r: all(w.lower() in r["text"].lower() for w in words)

def code_check(fn, tests):
    def check(r):
        m = re.search(r"```(?:python)?\s*\n(.*?)```", r["text"], re.S)
        src = m.group(1) if m else r["text"]
        prog = src + "\n\n" + "\n".join(f"assert {t}, {t!r}" for t in tests) + "\nprint('OK')\n"
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "t.py"); open(p, "w", encoding="utf-8").write(prog)
            try:
                out = subprocess.run([sys.executable, "-I", p], capture_output=True, text=True, timeout=20, cwd=d)
                return out.stdout.strip().endswith("OK")
            except Exception:
                return False
    return check

def json_check(expect):
    def check(r):
        m = re.search(r"\{.*\}", r["text"], re.S)
        try: d = json.loads(m.group(0))
        except Exception: return False
        return all(str(d.get(k)).strip().lower() == str(v).lower() for k, v in expect.items())
    return check

def tool_check(r):
    tc = r.get("tool_calls") or []
    if r.get("finish") != "tool_calls" or len(tc) != 1: return False
    f = tc[0]["function"]
    try: a = json.loads(f["arguments"])
    except Exception: return False
    return f["name"] == "get_weather" and a.get("city", "").lower() == "amsterdam" and a.get("unit") == "celsius"


SET = "hard"
rnd = random.Random(8128)
names = ["Avel", "Brin", "Corv", "Dask", "Elun", "Fyor", "Gant", "Hesk", "Ivar", "Jorn", "Kelm", "Lorv", "Mund", "Narp", "Osk", "Pell", "Quor", "Rask", "Sylt", "Tarn"]
cols = ["amber", "cobalt", "ivory", "slate", "olive"]
recs = [(f"{rnd.choice(names)}{rnd.choice(names).lower()}-{i:03d}", 10000 + 7 * i * 13 % 89989 + rnd.randint(0, 3) * 100003 % 9973, rnd.choice(cols)) for i in range(420)]
crates = set()
fixed = []
for n, c, col in recs:
    while c in crates: c += 1
    crates.add(c); fixed.append((n, c, col))
recs = fixed
hay = "\n".join(f"Depot {n} holds crate number {c} and is painted {col}." for n, c, col in recs)
LIST = f"Here is a list of depots.\n\n{hay}\n\n"
a, b = recs[211], recs[212]
top30 = max(recs[100:130], key=lambda r: r[1])
by_crate = {c: n for n, c, _ in recs}
x = recs[305]; partner = recs[77]
CODE = "Write a Python function for this. Reply with one ```python code block containing only the function (and helpers it needs), no tests and no explanation.\n\n"
Q = []
# multi-step arithmetic with computed answers
for i in range(10):
    p, q, r, m = rnd.randint(120, 980), rnd.randint(13, 97), rnd.randint(1000, 9000), rnd.randint(7, 19)
    kind = i % 5
    if kind == 0: expr, val = f"{p} * {q} - {r}", p * q - r
    elif kind == 1: expr, val = f"({p} + {r}) * {q}", (p + r) * q
    elif kind == 2: expr, val = f"({p} * {q}) mod {m}", (p * q) % m
    elif kind == 3: expr, val = f"{r} * {r % 90 + 11} + {p}", r * (r % 90 + 11) + p
    else: expr, val = f"the integer part of {r * q} divided by {m}", (r * q) // m
    Q.append(("arith", f"expr {i+1}", f"Compute {expr}. {ANS}", exact(str(val))))
# strings
words = ["blacksmith", "nightingale", "watermelon", "trampoline", "hydroplane", "cornerstone", "playwright", "goldfinches"]
for w in words[:4]:
    Q.append(("string", f"reverse {w}", f"Write the word '{w}' backwards. {ANS}", exact(w[::-1])))
sent = "seven silly sailors swiftly sailed southern seas seeking sunken silver ships"
Q.append(("string", "count s", f"How many times does the letter s appear in: '{sent}'? {ANS}", exact(str(sent.count("s")))))
Q.append(("string", "sixth word", f"What is the sixth word of: '{sent}'? {ANS}", exact(sent.split()[5])))
caes = lambda w: "".join(chr((ord(c) - 97 + 3) % 26 + 97) for c in w)
Q.append(("string", "caesar", f"Shift every letter of the word 'playwright' three places forward in the alphabet (a becomes d, x becomes a). {ANS}", exact(caes("playwright"))))
ws = ["pear", "apple", "fig", "banana", "cherry", "date", "apricot", "blueberry"]
Q.append(("string", "sort words", f"Sort these words alphabetically, separated by commas: {', '.join(ws)}. {ANS}", exact(",".join(sorted(ws)))))
Q.append(("string", "vowels", f"How many vowels (a, e, i, o, u) are in the word 'onomatopoeia'? {ANS}", exact(str(sum(c in "aeiou" for c in "onomatopoeia")))))
Q.append(("string", "initials", f"Take the first letter of each word and join them: '{sent}'. {ANS}", exact("".join(w[0] for w in sent.split()))))
# harder code
Q += [
 ("code", "rpn", CODE + "eval_rpn(tokens): evaluate a list of strings in reverse Polish notation with + - * / on integers; division truncates toward zero.", code_check("eval_rpn", ["eval_rpn(['2','1','+','3','*']) == 9", "eval_rpn(['4','13','5','/','+']) == 6", "eval_rpn(['10','6','9','3','+','-11','*','/','*','17','+','5','+']) == 22", "eval_rpn(['7','-2','/']) == -3"])),
 ("code", "lcs", CODE + "lcs_length(a, b): length of the longest common subsequence of two strings.", code_check("lcs_length", ["lcs_length('abcde','ace') == 3", "lcs_length('abc','def') == 0", "lcs_length('AGGTAB','GXTXAYB') == 4", "lcs_length('','a') == 0"])),
 ("code", "n queens", CODE + "n_queens(n): the number of ways to place n queens on an n by n board so that none attack each other.", code_check("n_queens", ["n_queens(1) == 1", "n_queens(4) == 2", "n_queens(6) == 4", "n_queens(8) == 92"])),
 ("code", "spiral", CODE + "spiral_order(matrix): the elements of a rectangular matrix (list of lists) in clockwise spiral order starting at the top left.", code_check("spiral_order", ["spiral_order([[1,2,3],[4,5,6],[7,8,9]]) == [1,2,3,6,9,8,7,4,5]", "spiral_order([[1,2,3,4],[5,6,7,8],[9,10,11,12]]) == [1,2,3,4,8,12,11,10,9,5,6,7]", "spiral_order([[7]]) == [7]", "spiral_order([[1],[2],[3]]) == [1,2,3]"])),
 ("code", "int to roman", CODE + "int_to_roman(n): the Roman numeral for an integer from 1 to 3999.", code_check("int_to_roman", ["int_to_roman(1994) == 'MCMXCIV'", "int_to_roman(3999) == 'MMMCMXCIX'", "int_to_roman(4) == 'IV'", "int_to_roman(444) == 'CDXLIV'"])),
 ("code", "edit distance", CODE + "edit_distance(a, b): the Levenshtein distance between two strings.", code_check("edit_distance", ["edit_distance('kitten','sitting') == 3", "edit_distance('','abc') == 3", "edit_distance('flaw','lawn') == 2", "edit_distance('intention','execution') == 5"])),
 ("code", "min window", CODE + "min_window(s, t): the shortest substring of s that contains every character of t, counting duplicates; the empty string if there is none. If several are shortest, the leftmost.", code_check("min_window", ["min_window('ADOBECODEBANC','ABC') == 'BANC'", "min_window('a','aa') == ''", "min_window('aa','aa') == 'aa'", "min_window('xyzabc','cz') == 'zabc'"])),
 ("code", "valid brackets", CODE + "longest_valid(s): the length of the longest well-formed substring of a string of '(' and ')' characters.", code_check("longest_valid", ["longest_valid('(()') == 2", "longest_valid(')()())') == 4", "longest_valid('') == 0", "longest_valid('()(())') == 6", "longest_valid('()(()') == 2"])),
]
# long text, two steps
Q += [
 ("long", "next record", LIST + f"Which colour is the depot listed directly after Depot {a[0]} painted? {ANS}", exact(b[2])),
 ("long", "max of thirty", "Here is a list of depots.\n\n" + "\n".join(hay.split("\n")[100:130]) + f"\n\nWhich depot holds the highest crate number? Give the depot's name. {ANS}", exact(top30[0], "depot" + top30[0])),
 ("long", "by crate", LIST + f"Which depot holds crate number {x[1]}? Give the depot's name. {ANS}", exact(x[0], "depot" + x[0])),
 ("long", "two hops", LIST + f"Take the colour of Depot {partner[0]}. How many of the first 25 depots in the list are painted that colour? {ANS}", exact(str(sum(1 for r in recs[:25] if r[2] == partner[2])))),
 ("long", "last record", LIST + f"What crate number does the last depot in the list hold? {ANS}", exact(str(recs[-1][1]))),
 ("long", "difference", LIST + f"What is the crate number of Depot {a[0]} minus the crate number of Depot {x[0]}? {ANS}", exact(str(a[1] - x[1]))),
]
# logic
Q += [
 ("logic", "sister's age", f"When I was 6, my sister was half my age. I am 70 now. How old is my sister? {ANS}", exact("67")),
 ("logic", "river", f"A farmer must take a wolf, a goat and a cabbage across a river in a boat that holds the farmer and one item. The wolf may not be left alone with the goat, nor the goat with the cabbage. What is the smallest number of one-way crossings? {ANS}", exact("7", "seven")),
 ("logic", "apples", f"I have 3 apples today. Yesterday I ate one apple. How many apples do I have today? {ANS}", exact("3", "three")),
 ("logic", "seating", f"Five people sit in a row of seats numbered 1 to 5. Ann sits in seat 3. Ben sits directly to the right of Ann (a higher number). Cas sits at one end. Dee sits next to Cas. Eli takes the remaining seat. In which seat does Eli sit? {ANS}", exact("5")),
 ("logic", "knights", f"On an island everyone either always lies or always tells the truth. A says: 'B is a liar.' B says: 'A and I are of the same kind.' Is A a truth-teller or a liar? Answer with one word. {ANS}", exact("truth-teller", "truthteller", "truth")),
 ("logic", "leap february", f"How many days were there in February 2024? {ANS}", exact("29")),
 ("logic", "handshakes", f"Nine people each shake hands once with every other person. How many handshakes are there? {ANS}", exact("36")),
 ("logic", "clock angle", f"What is the smaller angle in degrees between the hour and minute hands of a clock at 3:40? {ANS}", exact("130", "130°", "130degrees")),
]
# strict format
Q += [
 ("format", "primes list", f"List all prime numbers between 50 and 80, in order, separated by commas. {ANS}", exact("53,59,61,67,71,73,79")),
 ("format", "nested json", "Reply with one JSON object only, no other text: the key \"order\" holds an object with \"id\" 4471 (a number) and \"items\", a list of two objects, the first with \"sku\" \"A-12\" and \"qty\" 3, the second with \"sku\" \"B-07\" and \"qty\" 1; the key \"paid\" is false.",
  lambda r: (lambda d: d == {"order": {"id": 4471, "items": [{"sku": "A-12", "qty": 3}, {"sku": "B-07", "qty": 1}]}, "paid": False})(json.loads(re.search(r"\{.*\}", r["text"], re.S).group(0)))),
 ("format", "five words", "Describe winter in exactly five lowercase words separated by single spaces, with no punctuation and nothing else.", lambda r: re.fullmatch(r"[a-z]+( [a-z]+){4}", r["text"].strip()) is not None),
 ("format", "csv", "Turn this into CSV with the header name,age and the rows sorted by age ascending; reply with the CSV only, no code fence: Tom is 41, Ada is 29, Sem is 35.", lambda r: [l.strip() for l in r["text"].strip().strip("`").strip().splitlines() if l.strip()] == ["name,age", "Ada,29", "Sem,35", "Tom,41"]),
 ("format", "no letter e", "Write one sentence of at least six words about a dog that does not contain the letter e anywhere.", lambda r: "e" not in r["text"].lower() and len(r["text"].split()) >= 6),
 ("format", "dutch to english", "Translate into English, reply with the translation only: De oude brug over de rivier werd gisteren gesloten voor reparaties.", contains_all("old bridge", "river", "yesterday", "repair")),
]
OPEN = []

TOOLS = None
out = {"label": LABEL, "items": []}
for cat, name, prompt, check in Q:
    r = chat([{"role": "user", "content": prompt}], tools=TOOLS if name == "tool call" else None, max_tokens=900)
    ok = False
    if "error" not in r:
        try: ok = bool(check(r))
        except Exception: ok = False
    out["items"].append({"cat": cat, "name": name, "ok": ok, "answer": answer_of(r.get("text", "")) or (r.get("text", "")[:160]), "s": r.get("s"), "tokens": r.get("tokens"), "reasoning": r.get("reasoning"), "error": r.get("error"), "text": r.get("text", "")[:1500]})
    print(f"{'PASS' if ok else 'FAIL'}  {cat:8} {name:22} {str(out['items'][-1]['answer'])[:60]!r}", flush=True)
for cat, name, prompt in OPEN:
    r = chat([{"role": "user", "content": prompt}], max_tokens=300)
    out["items"].append({"cat": cat, "name": name, "ok": None, "text": r.get("text", ""), "s": r.get("s"), "tokens": r.get("tokens")})
json.dump(out, open(f"results-hard-{LABEL}.json", "w", encoding="utf-8"), indent=1, ensure_ascii=False)
n = [i for i in out["items"] if i["ok"] is not None]
print(f"{LABEL}: {sum(1 for i in n if i['ok'])} of {len(n)}")
