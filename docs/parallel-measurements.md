# Several people on one engine: measurements

Measured on 2026-11-07 on the owner's PC: RTX 5090 32 GB, Qwen3.8-27B-UD-Q5_K_XL, llama.cpp b12125 CUDA 13.4, `-c 131072 -ctk f16 -ctv f16 -fa on -ngl all -t 8`. The engine ran directly on 127.0.0.1, not through the agent or its sandbox. Answers had a fixed length (`ignore_eos`, 600 tokens) and short prompts (about 65 tokens), unless said otherwise. Script: a node script that started `llama-server` per configuration and sent requests at the same time.

## Speed

| Slots (`-np`) | KV | People asking at once | Speed each | Total |
|---|---|---|---|---|
| 1 | split | 1 | 67 tok/s | 67 tok/s |
| 2 | split | 2 | 62 tok/s | 124 tok/s |
| 4 | split | 4 | 56 tok/s | 221 tok/s |
| 4 | shared (`-kvu`) | 4 | 56 tok/s | 224 tok/s |

One person alone on a 2- or 4-slot engine gets the same 67 tok/s as on 1 slot.

## Memory

The total context sets the KV cache, so more slots with the same `-c` cost almost nothing: 27.2 GB loaded with 1 slot, 27.3 GB with 2, 27.6 GB with 4, and about 30.1 GB in use while 4 answered.

## Long prompts

- Someone joining with a 58,000-token prompt: it took 20 s to read. The person already reading an answer slowed to about 29 tok/s on average over that time and never froze (longest pause 1 s).
- Split KV: each slot gets `-c / -np` (65,536 with 2, 32,768 with 4). A request larger than its slot is refused at once with `exceed_context_size_error`, and nobody else is affected.
- Shared KV (`-kvu`): four requests of about 72,000 tokens each, more than the pool together, were all accepted, worked for 49 s, then all four failed with "Context size has been exceeded". One person's long prompt can end everyone's answer. The engine recovered and served normally afterwards.
- Not measured: large requests that fit the shared pool together (the two-slot tests were sized wrongly: a filler word was about 3 tokens).

## Conclusion

Split KV: predictable, and people cannot hurt each other. Each person's context is the total divided by the slots, so the total stays what the host chose and the memory does not change. The cost is context per person, and a reload to change the number of slots.

## Measured again on b13056 (2026-12-08)

The engine moved to llama.cpp b13056 (CUDA 13.5). Same PC and model, driver 621.14, `-c 131072 -ctk f16 -ctv f16 -fa on`,
all layers, `-t 8`, 600-token answers (`ignore_eos`) and short prompts (about 55 tokens), as above. This time the engine was
started with the agent's own flags (`BuildArgs`, so `-no-kvu` unless `-kvu` is added) at low integrity on 127.0.0.1, and
b12125 was measured again the same day. Memory is the rise above the card's level before the start (about 2.0 GB for the
desktop), 1.5 s after the engine was ready, and the highest rise while answering.

| Slots (`-np`) | KV | People asking at once | b13056 each | b13056 total | b12125 each, same day | b12125 total |
|---|---|---|---|---|---|---|
| 1 | split | 1 | 69.5, 70.1 tok/s | 70 tok/s | 68.1, 68.6 tok/s | 68 tok/s |
| 2 | split | 2 | 65.2 tok/s | 128 tok/s | 64.0 tok/s | 126 tok/s |
| 4 | split | 4 | 61.4 tok/s | 241 tok/s | 57.9 tok/s | 227 tok/s |
| 4 | shared (`-kvu`) | 4 | 61.4 tok/s | 240 tok/s | 58.1 tok/s | 228 tok/s |

One person alone on the 4-slot engine: 70.0 tok/s on b13056 (67.8 on b12125). Memory is the same on both tags to within
1 MiB: 27,227 MiB loaded with 1 slot, 27,314 with 2, 27,582 with 4 (27,679 shared), and at most 27,604 MiB while four
answered. Total on the card with the desktop: about 29.6 GB.

A prompt larger than its slot is still refused at once with `400` while the other answer goes on
(`TestSharedEngineReal`, in the AppContainer). The long-prompt tests above were not repeated.
