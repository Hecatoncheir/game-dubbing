"""Локальный русский синтез на Qwen3-TTS с адаптерами Spero-1."""
import json
import os
import random
import subprocess
import sys
import traceback
from pathlib import Path

replies, sys.stdout = sys.stdout, sys.stderr
import numpy as np
import soundfile as sf
import torch
from qwen_tts import Qwen3TTSModel
from safetensors import safe_open
from safetensors.torch import load_file

mode, directory, requested_device, budget, *args = sys.argv[1:]
base = Path(os.environ["SPERO_BASE"])
weights = Path(directory)
device = "cuda:0" if requested_device == "GPU" else "cpu"
recipe = "spero1-qwen17-stock-r8-a16-v1"


def configure():
    torch.set_num_threads(int(os.environ.get("OMP_NUM_THREADS", 3)))
    torch.set_num_interop_threads(1)
    if device != "cpu":
        if not torch.cuda.is_available():
            raise RuntimeError("PyTorch не видит видеокарту NVIDIA")
        free, total = torch.cuda.mem_get_info()
        reserve = int(os.environ.get("GAME_DUBBING_VRAM_RESERVE_MIB", "1024")) * 2**20
        allowance = min(int(budget), free - reserve)
        if allowance < 4 * 2**30:
            raise torch.cuda.OutOfMemoryError("Недостаточно видеопамяти для Spero-1")
        torch.cuda.set_per_process_memory_fraction(min(1., allowance / total))


def load_model():
    dtype = torch.bfloat16 if device == "cpu" or torch.cuda.is_bf16_supported() else torch.float16
    q = Qwen3TTSModel.from_pretrained(str(base), device_map=device, dtype=dtype,
                                       attn_implementation="sdpa")
    q.model.eval().requires_grad_(False)
    # Энкодер кодека принимает исходную запись в float32.
    q.model.speech_tokenizer.model.float()
    return q


def character_voice(path):
    with safe_open(path, framework="pt", device="cpu") as f:
        meta = f.metadata() or {}
    if meta.get("recipe") != recipe or meta.get("voice") not in ("spero-f1", "spero-m1"):
        raise ValueError("Адаптер персонажа несовместим с этой версией Spero-1")
    return meta["voice"]


class StockVoices:
    def __init__(self, q):
        self.layers = dict(q.model.talker.named_modules())
        self.manifest = json.loads((weights / "manifest.json").read_text())
        self.previous_targets = set()

    @torch.no_grad()
    def apply(self, voice, personal=""):
        if personal:
            voice = character_voice(personal)
        anchor = self.manifest["anchor"]
        stock = self.manifest["voices"][voice]
        deltas = {}
        for file, cfg in [(anchor["file"], anchor), (stock["adapter"], stock)]:
            tensors = load_file(weights / file)
            for key, a in tensors.items():
                target, sep, _ = key.partition(".adapter.lora_a")
                if sep:
                    b = tensors[target + ".adapter.lora_b"]
                    deltas.setdefault(target, []).append((a, b, cfg["lora_alpha"] / cfg["lora_rank"]))
        extra = {}
        if personal:
            tensors = load_file(personal)
            for key, a in tensors.items():
                if key.endswith(".lora_A.weight"):
                    name = key.removeprefix("base_model.model.").removesuffix(".lora_A.weight")
                    extra[name] = (a, tensors[key.replace(".lora_A.", ".lora_B.")])
            if not extra:
                raise ValueError("Пустая LoRA персонажа Spero-1")
        targets = set(deltas) | set(extra)
        # Берём исходные значения из mmap файла при каждой смене персонажа.
        # Так предыдущий голос не накапливается в весах.
        with safe_open(base / "model.safetensors", framework="pt", device="cpu") as original:
            for name in sorted(targets | self.previous_targets):
                weight = self.layers[name].weight
                merged = original.get_tensor("talker." + name + ".weight").to(torch.float32, copy=True)
                for a, b, scale in deltas.get(name, ()):
                    merged.addmm_(b, a, alpha=scale)
                if name in extra:
                    a, b = extra[name]
                    merged = merged.to(weight.dtype).float()
                    merged.addmm_(b.float(), a.float(), alpha=2.)
                weight.copy_(merged)
        self.previous_targets = targets


def synthesize(q, req):
    raw = subprocess.check_output(["ffmpeg", "-nostdin", "-v", "error", "-i", req["reference"],
                                   "-f", "f32le", "-ac", "1", "-ar", "24000", "pipe:1"])
    prompt = q.create_voice_clone_prompt(ref_audio=(np.frombuffer(raw, "<f4").copy(), 24000),
                                        ref_text=req["transcript"])
    text = req["text"]
    frames = min(2048, max(128, 3 * len(text)))
    for seed in (124, 230, 731):
        random.seed(seed)
        np.random.seed(seed)
        torch.manual_seed(seed)
        wavs, rate = q.generate_voice_clone(text=text, language="Russian", voice_clone_prompt=prompt,
            non_streaming_mode=False, do_sample=True, temperature=.9, top_k=50, top_p=1.,
            repetition_penalty=1.05, subtalker_dosample=True, subtalker_temperature=.9,
            subtalker_top_k=50, subtalker_top_p=1., max_new_tokens=frames)
        audio = np.asarray(wavs[0], dtype=np.float32).reshape(-1)
        if (rate == 24000 and rate // 8 <= audio.size < (frames - 1) * rate / 12.5
                and np.isfinite(audio).all() and np.abs(audio).max() > .001):
            sf.write(req["output"], audio, rate, subtype="PCM_16")
            return
    raise ValueError("Spero-1 не завершила реплику корректно за три попытки")


@torch.inference_mode()
def serve():
    configure()
    q = load_model()
    stock = StockVoices(q)
    active = None
    print('{"ready":true}', file=replies, flush=True)
    for line in sys.stdin:
        req = json.loads(line)
        key = (req["voice"], req["adapter"])
        if key != active:
            stock.apply(*key)
            active = key
        synthesize(q, req)
        print('{"ready":true}', file=replies, flush=True)


if mode == "serve":
    try:
        serve()
    except Exception as exc:
        traceback.print_exc()
        print(json.dumps({"error": str(exc), "oom": isinstance(exc, torch.cuda.OutOfMemoryError),
                          "unavailable": device != "cpu" and not torch.cuda.is_available()}),
              file=replies, flush=True)
        sys.exit(1)
