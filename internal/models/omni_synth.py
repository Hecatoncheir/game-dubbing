"""Локальный синтез OmniVoice. Один процесс обслуживает последовательные реплики."""
import json
import math
import os
import sys
import traceback
from pathlib import Path

replies, sys.stdout = sys.stdout, sys.stderr

import numpy as np
import soundfile as sf
import torch
from omnivoice import OmniVoice, OmniVoiceGenerationConfig
from peft import LoraConfig, get_peft_model, get_peft_model_state_dict, set_peft_model_state_dict
from safetensors.torch import load_file
from scipy.signal import resample_poly

mode, weights, requested_device, budget, *args = sys.argv[1:]
device = "cuda" if requested_device == "GPU" else "cpu"


def configure():
    torch.set_num_threads(int(os.environ.get("OMP_NUM_THREADS", 3)))
    if device == "cuda":
        if not torch.cuda.is_available():
            raise RuntimeError("PyTorch не видит видеокарту NVIDIA")
        free, total = torch.cuda.mem_get_info()
        reserve = int(os.environ.get("GAME_DUBBING_VRAM_RESERVE_MIB", "1024")) * 2**20
        allowance = min(int(budget), free - reserve)
        if allowance <= 0:
            raise torch.cuda.OutOfMemoryError("Исчерпан бюджет видеопамяти OmniVoice")
        torch.cuda.set_per_process_memory_fraction(min(1., allowance / total))


def load_model():
    dtype = torch.float32 if device == "cpu" else (
        torch.bfloat16 if torch.cuda.is_bf16_supported() else torch.float16)
    model = OmniVoice.from_pretrained(weights, device_map=device, dtype=dtype,
                                      attn_implementation="sdpa", local_files_only=True)
    model.llm.config.use_cache = False
    return model.eval()


def read_audio(path, sample_rate):
    wav, rate = sf.read(path, dtype="float32", always_2d=True)
    if not len(wav) or not np.isfinite(wav).all():
        raise ValueError(f"Некорректный образец голоса: {path}")
    div = math.gcd(rate, sample_rate)
    return torch.from_numpy(resample_poly(wav.mean(axis=1), sample_rate // div, rate // div).copy())


def attach_adapter(model):
    config = LoraConfig(r=8, lora_alpha=16, lora_dropout=.05, bias="none",
                        target_modules=r"llm\.layers\.\d+\.self_attn\.(q_proj|k_proj|v_proj|o_proj)")
    return get_peft_model(model, config)


def load_adapter(model, path):
    state = load_file(path)
    expected = get_peft_model_state_dict(model, save_embedding_layers=False)
    if state.keys() != expected.keys() or any(
        t.shape != expected[k].shape or not torch.isfinite(t).all() for k, t in state.items()
    ):
        raise ValueError("Адаптер персонажа несовместим с OmniVoice")
    set_peft_model_state_dict(model, state)


@torch.inference_mode()
def synthesize(model, req):
    wave = read_audio(req["reference"], model.sampling_rate)
    hop = model.audio_tokenizer.config.hop_length
    if wave.numel() < hop:
        wave = torch.nn.functional.pad(wave, (0, hop - wave.numel()))
    ref_text = req["transcript"].strip()
    if not ref_text:
        raise ValueError("Для образца OmniVoice нужна расшифровка")
    prompt = model.create_voice_clone_prompt((wave, model.sampling_rate), ref_text, preprocess_prompt=False)
    cfg = OmniVoiceGenerationConfig(num_step=40, denoise=False, postprocess_output=False,
                                    pad_duration=0, fade_duration=.015)
    torch.manual_seed(req["seed"])
    y = model.generate(text=req["text"], language="ru", voice_clone_prompt=prompt,
                       generation_config=cfg)[0].reshape(-1)
    if not np.isfinite(y).all():
        raise ValueError("OmniVoice вернула некорректные отсчёты")
    # При подгонке Go считает отсчёты до 32 PCM16 технической тишиной.
    # Требуем в сумме 10 мс выше порога, чтобы одного щелчка было недостаточно.
    if np.count_nonzero(np.abs(y) >= 33 / 32768) < math.ceil(model.sampling_rate / 100):
        return False
    sf.write(req["output"], y, model.sampling_rate, subtype="PCM_16")
    return True


def reply(**fields):
    print(json.dumps(fields, ensure_ascii=False), file=replies, flush=True)


def serve():
    configure()
    model = load_model()
    wrapped = None
    active = ""
    reply(ready=True)
    for line in sys.stdin:
        req = json.loads(line)
        path = req["adapter"]
        if path != active:
            if path:
                if wrapped is None:
                    wrapped = attach_adapter(model)
                load_adapter(wrapped, path)
                wrapped.eval()
            elif wrapped is not None:
                model = wrapped.unload().eval()
                wrapped = None
            active = path
        if synthesize(model, req):
            reply(ready=True)
        else:
            reply(inaudible=True)


if mode == "serve":
    try:
        serve()
    except Exception as exc:
        traceback.print_exc(file=sys.stderr)
        reply(error=str(exc), oom=device == "cuda" and isinstance(exc, torch.OutOfMemoryError),
              unavailable=device == "cuda" and not torch.cuda.is_available())
        sys.exit(1)
