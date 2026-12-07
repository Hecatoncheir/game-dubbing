"""Локальный синтез и обучение адаптеров CosyVoice 3. Корпус и пути передаёт Go."""

import json
import math
import os
import random
import sys

import numpy as np
import soundfile as sf
import torch
from cosyvoice.cli.cosyvoice import AutoModel
from peft import LoraConfig, inject_adapter_in_model
from safetensors.torch import load_file, save_file


def attach_adapter(lm):
    lm.requires_grad_(False)
    config = LoraConfig(r=8, lora_alpha=16, target_modules=["q_proj", "k_proj", "v_proj", "o_proj"])
    inject_adapter_in_model(config, lm.llm.model)
    return {name: p for name, p in lm.named_parameters() if p.requires_grad}


def synthesize(model, reference, text, output, adapter):
    if adapter:
        params = attach_adapter(model.model.llm)
        saved = load_file(adapter)
        if params.keys() != saved.keys():
            raise ValueError("Адаптер не соответствует CosyVoice 3")
        with torch.no_grad():
            for name, p in params.items():
                p.copy_(saved[name])
        model.model.llm.eval()
    direction = "Speak naturally in Russian, following the punctuation."
    if text.rstrip().endswith("[sigh]"):
        direction += " After the last word, give an audible sigh."
    elif "[breath]" in text or "[sigh]" in text:
        direction += " Make the indicated breath or sigh audible where it is marked."
    instruction = "You are a helpful assistant. " + direction + "<|endofprompt|>"
    with torch.inference_mode():
        parts = model.inference_instruct2(text, instruction, reference, stream=False, text_frontend=False)
        audio = torch.cat([part["tts_speech"] for part in parts], dim=-1).flatten().cpu().numpy()
    if not audio.size or not np.isfinite(audio).all() or np.max(np.abs(audio)) < 1e-5:
        raise RuntimeError("CosyVoice вернула пустую или повреждённую запись")
    sf.write(output, audio, model.sample_rate, subtype="PCM_16")


def encode(frontend, rows):
    instruction, length = frontend._extract_text_token("You are a helpful assistant.<|endofprompt|>")
    batches = []
    for i, row in enumerate(rows, 1):
        text, text_len = frontend._extract_text_token(row["text"])
        speech, speech_len = frontend._extract_speech_token(row["audio"])
        batches.append(dict(text_token=text, text_token_len=text_len, speech_token=speech,
                            speech_token_len=speech_len, instruct_token=instruction, instruct_token_len=length))
        print(f"Кодирование образцов · {i}/{len(rows)}", flush=True)
    return batches


def train(model, manifest, output):
    lm = model.model.llm
    device = model.model.device
    del model.model.flow, model.model.hift
    lm.llm.model.config.use_cache = False
    params = attach_adapter(lm)
    with open(manifest, encoding="utf-8") as f:
        batches = encode(model.frontend, json.load(f))
    del model
    rng = random.Random(124)
    rng.shuffle(batches)
    holdout = max(2, len(batches) // 10)
    validation, training = batches[:holdout], batches[holdout:]
    optimizer = torch.optim.AdamW(params.values(), lr=3e-5)
    best = math.inf
    for epoch in range(1, 4):
        lm.train()
        rng.shuffle(training)
        for i, batch in enumerate(training, 1):
            optimizer.zero_grad(set_to_none=True)
            loss = lm(batch, device)["loss"]
            if not torch.isfinite(loss):
                raise ValueError("Неконечная ошибка обучения CosyVoice")
            loss.backward()
            torch.nn.utils.clip_grad_norm_(params.values(), 1.0, error_if_nonfinite=True)
            optimizer.step()
            print(f"Образец {i}/{len(training)} · проход {epoch}/3", flush=True)
        lm.eval()
        # Одинаковое чередование режимов ввода на контрольных записях для каждой эпохи.
        with torch.no_grad():
            random.seed(124)
            score = sum(lm(batch, device)["loss"].item() for batch in validation) / len(validation)
        if not math.isfinite(score):
            raise ValueError("Неконечная контрольная ошибка CosyVoice")
        print(f"Проход {epoch}/3 · ошибка на {holdout} контрольных записях {score:.4f}", flush=True)
        if score < best:
            best = score
            save_file({n: p.detach().cpu().contiguous() for n, p in params.items()}, output)


mode, weights, device, budget, *args = sys.argv[1:]
torch.set_num_threads(3)
if device == "GPU":
    if not torch.cuda.is_available():
        raise RuntimeError("PyTorch не видит выбранную видеокарту NVIDIA")
    free, total = torch.cuda.mem_get_info()
    reserve = int(os.environ.get("GAME_DUBBING_VRAM_RESERVE_MIB", "1024")) * 2**20
    allowance = min(int(budget), free - reserve)
    if allowance <= 0:
        raise RuntimeError("Недостаточно свободной видеопамяти для CosyVoice")
    torch.cuda.set_per_process_memory_fraction(min(1.0, allowance / total))
model = AutoModel(model_dir=weights, fp16=False)
random.seed(124)
np.random.seed(124)
torch.manual_seed(124)
if mode == "train":
    train(model, *args)
else:
    synthesize(model, *args)
