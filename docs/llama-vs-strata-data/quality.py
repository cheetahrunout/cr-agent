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

# A long text with one fact to find again: 240 made-up records, the question asks for one from the middle.
rnd = random.Random(20261208)
names = ["Avel", "Brin", "Corv", "Dask", "Elun", "Fyor", "Gant", "Hesk", "Ivar", "Jorn", "Kelm", "Lorv", "Mund", "Narp", "Osk", "Pell", "Quor", "Rask", "Sylt", "Tarn"]
recs = [(f"{rnd.choice(names)}{rnd.choice(names).lower()}-{i:03d}", rnd.randint(10000, 99999), rnd.choice(["amber", "cobalt", "ivory", "slate", "olive"])) for i in range(240)]
haystack = "\n".join(f"Depot {n} holds crate number {c} and is painted {col}." for n, c, col in recs)
needle = recs[137]; needle2 = recs[61]

TOOLS = [{"type": "function", "function": {"name": "get_weather", "description": "Get the current weather for a city",
          "parameters": {"type": "object", "properties": {"city": {"type": "string"}, "unit": {"type": "string", "enum": ["celsius", "fahrenheit"]}}, "required": ["city", "unit"]}}}]
CODE = "Write a Python function for this. Reply with one ```python code block containing only the function (and helpers it needs), no tests and no explanation.\n\n"

Q = [
 # reasoning and arithmetic, exact answers
 ("math", "sum of products", f"What is 17*23 + 19*31? {ANS}", exact("980")),
 ("math", "big multiplication", f"What is 123456789 * 9? {ANS}", exact("1111111101")),
 ("math", "clock", f"A train leaves at 14:35 and the trip takes 2 hours 47 minutes. At what time does it arrive (24-hour HH:MM)? {ANS}", exact("17:22")),
 ("math", "primes", f"What is the sum of all prime numbers below 30? {ANS}", exact("129")),
 ("math", "modulo", f"What is 2^10 mod 7? {ANS}", exact("2")),
 ("math", "dice", f"Two fair six-sided dice are rolled. What is the probability that the sum is 8, as a fraction in lowest terms? {ANS}", exact("5/36")),
 ("math", "sequence", f"What is the next number: 2, 6, 12, 20, 30, ? {ANS}", exact("42")),
 ("math", "hex", f"What is hexadecimal 1F4 in decimal? {ANS}", exact("500")),
 ("math", "weekday", f"Today is Wednesday. What day of the week is it 100 days from now? {ANS}", exact("friday")),
 ("math", "compound", f"A shop raises a price of 80 euros by 25 percent and then lowers the new price by 25 percent. What is the final price in euros? {ANS}", exact("75", "75euros", "€75", "75.00", "75eur")),
 # trick questions
 ("trick", "bat and ball", f"A bat and a ball cost 1.10 euros together. The bat costs 1.00 euro more than the ball. How much does the ball cost, in euros? {ANS}", exact("0.05", "€0.05", "0.05euros", "5cents", "0.05euro")),
 ("trick", "machines", f"If 3 machines make 3 widgets in 3 minutes, how many minutes do 100 machines need to make 100 widgets? {ANS}", exact("3", "3minutes")),
 ("trick", "sisters", f"Sally has 3 brothers. Each of her brothers has 2 sisters. How many sisters does Sally have? {ANS}", exact("1", "one")),
 ("trick", "sheep", f"A farmer has 17 sheep. All but 9 die. How many sheep does the farmer have left? {ANS}", exact("9", "nine")),
 ("trick", "months", f"How many months of the year have 28 days? {ANS}", exact("12", "twelve", "all12", "all")),
 ("trick", "heights", f"Alice is taller than Bob. Bob is taller than Carol. Dave is shorter than Carol. Who is the second shortest? {ANS}", exact("carol")),
 # letters and words: tokenisation makes these hard
 ("letters", "count r", f"How many times does the letter r appear in the phrase 'strawberry raspberry'? {ANS}", exact("6", "six")),
 ("letters", "reverse", f"Write the word 'transformer' backwards. {ANS}", exact("remrofsnart")),
 ("letters", "count words", f"How many words are in this sentence: 'The quick brown fox jumps over the lazy dog near the old river bank'? {ANS}", exact("14", "fourteen")),
 ("letters", "sort", f"Sort these numbers from smallest to largest, separated by commas: 42, 7, 19, 7, 88, 3. {ANS}", exact("3,7,7,19,42,88")),
 # code, run against tests
 ("code", "palindrome", CODE + "is_palindrome(s): True if s reads the same forwards and backwards, ignoring case and every character that is not a letter or digit.", code_check("is_palindrome", ["is_palindrome('A man, a plan, a canal: Panama')", "not is_palindrome('race a car')", "is_palindrome('')", "is_palindrome('0P') is False"])),
 ("code", "merge intervals", CODE + "merge_intervals(intervals): given a list of [start, end] lists in any order, return the merged list of overlapping intervals sorted by start. Touching intervals such as [1,2] and [2,3] merge.", code_check("merge_intervals", ["merge_intervals([[1,3],[2,6],[8,10],[15,18]]) == [[1,6],[8,10],[15,18]]", "merge_intervals([[4,5],[1,4]]) == [[1,5]]", "merge_intervals([]) == []", "merge_intervals([[1,10],[2,3],[4,5]]) == [[1,10]]"])),
 ("code", "roman", CODE + "roman_to_int(s): convert a Roman numeral string to an integer.", code_check("roman_to_int", ["roman_to_int('MCMXCIV') == 1994", "roman_to_int('LVIII') == 58", "roman_to_int('IX') == 9", "roman_to_int('MMMCMXCIX') == 3999"])),
 ("code", "flatten", CODE + "flatten(nested): flatten an arbitrarily nested list of integers into a flat list, keeping order.", code_check("flatten", ["flatten([1,[2,[3,[4]],5],[],[[6]]]) == [1,2,3,4,5,6]", "flatten([]) == []"])),
 ("code", "nth prime", CODE + "nth_prime(n): return the n-th prime number, with nth_prime(1) == 2.", code_check("nth_prime", ["nth_prime(1) == 2", "nth_prime(10) == 29", "nth_prime(100) == 541", "nth_prime(1000) == 7919"])),
 ("code", "word frequency", CODE + "top_words(text, k): return the k most frequent words as a list of (word, count) tuples, lowercased, words being runs of letters; order by count descending, then alphabetically.", code_check("top_words", ["top_words('the cat The dog the Cat bird', 2) == [('the', 3), ('cat', 2)]", "top_words('b a b a c', 3) == [('a', 2), ('b', 2), ('c', 1)]", "top_words('', 3) == []"])),
 # structure and instructions
 ("format", "json extraction", "Extract the facts from this note as one JSON object with exactly the keys name, date (ISO format YYYY-MM-DD), amount (a number, no currency) and city. Reply with the JSON only.\n\nNote: On the third of March 2025 Mrs. Ilse van der Berg paid one thousand two hundred fifty euros and fifty cents at our Utrecht office.", json_check({"name": "Ilse van der Berg", "date": "2025-03-03", "amount": "1250.5", "city": "Utrecht"})),
 ("format", "tool call", "What is the weather in Amsterdam right now, in celsius? Use the tool.", tool_check),
 ("format", "three words", "Describe the sea in exactly three lowercase words, separated by single spaces, with no punctuation and nothing else.", lambda r: re.fullmatch(r"[a-z]+ [a-z]+ [a-z]+", r["text"].strip()) is not None),
 ("format", "translation", "Translate into Dutch, reply with the translation only: The cat sleeps on the warm windowsill.", contains_all("kat", "slaapt", "vensterbank")),
 ("format", "refuse to invent", f"The list below has depots. What crate number does Depot Zzyzx-999 hold? If the list does not say, answer exactly UNKNOWN. {ANS}\n\n" + "\n".join(haystack.split("\n")[:30]), exact("unknown")),
 # long text: find one fact again
 ("long", "find in 240 records", f"Here is a list of depots.\n\n{haystack}\n\nWhat crate number does Depot {needle[0]} hold? {ANS}", exact(str(needle[1]))),
 ("long", "find colour", f"Here is a list of depots.\n\n{haystack}\n\nWhat colour is Depot {needle2[0]} painted? {ANS}", exact(needle2[2])),
 ("long", "count colour", f"Here is a list of depots.\n\n" + "\n".join(haystack.split("\n")[:40]) + f"\n\nHow many of these depots are painted cobalt? {ANS}", exact(str(sum(1 for r in recs[:40] if r[2] == "cobalt")))),
 # knowledge
 ("facts", "capital", f"What is the capital of Australia? {ANS}", exact("canberra")),
 ("facts", "tungsten", f"What is the chemical symbol for tungsten? {ANS}", exact("w")),
 ("facts", "berlin wall", f"In what year did the Berlin Wall fall? {ANS}", exact("1989")),
 ("facts", "speed of light", f"What is the speed of light in vacuum in metres per second, as an exact integer? {ANS}", exact("299792458", "299792458m/s")),
 ("facts", "dutch province", f"Which Dutch province has Maastricht as its capital? {ANS}", exact("limburg")),
 ("facts", "big-O", f"What is the worst-case time complexity of quicksort, in big-O notation? {ANS}", exact("o(n^2)", "o(n²)", "o(n2)")),
]
OPEN = [
 ("open", "explain", "Explain recursion to a ten-year-old in exactly three sentences."),
 ("open", "limerick", "Write a limerick about a graphics card that is too hot."),
 ("open", "argue", "Give the single strongest argument against using a hash map when a sorted array would do, in at most 60 words."),
]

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
json.dump(out, open(f"results-{LABEL}.json", "w", encoding="utf-8"), indent=1, ensure_ascii=False)
n = [i for i in out["items"] if i["ok"] is not None]
print(f"{LABEL}: {sum(1 for i in n if i['ok'])} of {len(n)}")
