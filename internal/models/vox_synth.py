"""Локальный обработчик VoxCPM2 для синтеза и обучения с единым форматом LoRA."""
import json
import math
import os
import random
import sys
import traceback
from pathlib import Path

mode, directory, requested_device, budget, *args = sys.argv[1:]
if mode == "serve":
    replies = os.fdopen(os.dup(1), "w", encoding="utf-8", buffering=1)
    os.dup2(2, 1)

import numpy as np
import soundfile as sf
import torch
from accelerate import init_empty_weights
from safetensors.torch import load_file, save_file
from transformers import LlamaTokenizerFast
from voxcpm import VoxCPM
from voxcpm.model.voxcpm2 import AudioVAEV2, LoRAConfig, VoxCPM2Model, VoxCPMConfig

weights = Path(directory)
device = "cuda" if requested_device == "GPU" else "cpu"
config = VoxCPMConfig.model_validate_json((weights / "config.json").read_text())
config.max_length = min(config.max_length, 2048)
adapter_config = LoRAConfig(enable_lm=True, enable_dit=True, enable_proj=False, r=8, alpha=16, dropout=0.0)


class DeviceUnavailable(RuntimeError):
    pass


def configure():
    torch.set_num_threads(int(os.environ.get("OMP_NUM_THREADS", "3")))
    if device == "cuda":
        if not torch.cuda.is_available():
            raise DeviceUnavailable("PyTorch не видит видеокарту NVIDIA")
        free, total = torch.cuda.mem_get_info()
        reserve = int(os.environ.get("GAME_DUBBING_VRAM_RESERVE_MIB", "1024")) * 2**20
        allowance = min(int(budget), free - reserve)
        if allowance <= 0:
            raise torch.cuda.OutOfMemoryError("Исчерпан бюджет видеопамяти VoxCPM2")
        torch.cuda.set_per_process_memory_fraction(min(1.0, allowance / total))


def seed(value):
    random.seed(value)
    np.random.seed(value)
    torch.manual_seed(value)


def audio_vae():
    vae = AudioVAEV2(config=config.audio_vae_config)
    state = torch.load(weights / "audiovae.pth", mmap=True, weights_only=True, map_location="cpu")
    vae.load_state_dict(state.get("state_dict", state), strict=True, assign=True)
    return vae.to(device).eval().requires_grad_(False)


def voice_model():
    tokenizer = LlamaTokenizerFast.from_pretrained(weights)
    with init_empty_weights():
        vae = AudioVAEV2(config=config.audio_vae_config)
        model = VoxCPM2Model(config, tokenizer, vae, device=device)
    del model.audio_vae
    result = model.load_state_dict(load_file(weights / "model.safetensors"), strict=False, assign=True)
    if result.missing_keys or any(not k.startswith("audio_vae.") for k in result.unexpected_keys):
        raise ValueError("Неполные базовые веса VoxCPM2")
    model.to(device=device, dtype=model._dtype()).requires_grad_(False)
    model.lora_config = adapter_config
    model._apply_lora()
    return model.to(device)


def select_adapter(model, path):
    if path:
        loaded, skipped = model.load_lora_weights(path)
        expected = {key for key, _ in model.named_parameters() if "lora_" in key}
        if skipped or set(loaded) != expected:
            raise ValueError("Несовместимые веса LoRA VoxCPM2")
    model.set_lora_enabled(bool(path))


def serve():
    configure()
    seed(124)
    model = voice_model()
    model.to(dtype=model._dtype()).eval()
    model.audio_vae = audio_vae()
    pipeline = VoxCPM.__new__(VoxCPM)
    pipeline.tts_model, pipeline.denoiser, pipeline.text_normalizer = model, None, None
    active = None
    print('{"ready":true}', file=replies, flush=True)
    for line in sys.stdin:
        request = json.loads(line)
        adapter = request["adapter"]
        if active != adapter:
            select_adapter(model, adapter)
            active = adapter
        seed(124)
        with torch.inference_mode():
            samples = pipeline.generate(text=request["text"], reference_wav_path=request["reference"],
                                        cfg_value=2.0, inference_timesteps=10, max_len=1024)
        if not samples.size or not np.isfinite(samples).all() or np.max(np.abs(samples)) < .0001:
            raise ValueError("VoxCPM2 вернула пустой дубль")
        sf.write(request["output"], np.clip(samples, -1, 1), model.sample_rate, subtype="PCM_16")
        print('{"ready":true}', file=replies, flush=True)


if mode == "serve":
    try:
        serve()
    except Exception as error:
        traceback.print_exc()
        print(json.dumps({"error": str(error), "oom": isinstance(error, torch.cuda.OutOfMemoryError),
                          "unavailable": isinstance(error, DeviceUnavailable)}), file=replies, flush=True)
        sys.exit(1)
