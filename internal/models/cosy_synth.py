"""Локальный синтез и обучение адаптеров CosyVoice 3. Корпус и пути передаёт Go."""

import json
import math
import os
import random
import sys
import threading
import traceback

# Библиотеки могут писать в stdout даже из нативного кода. Оставляем
# исходный stdout исключительно для ответов на последовательные запросы Go.
worker = sys.argv[1] == "serve"
if worker:
    replies = os.fdopen(os.dup(1), "w", encoding="utf-8", buffering=1)
    os.dup2(2, 1)

import numpy as np
import soundfile as sf
import torch
from cosyvoice.cli.cosyvoice import AutoModel
from peft import LoraConfig, inject_adapter_in_model
from peft.tuners.tuners_utils import BaseTunerLayer
from safetensors.torch import load_file, save_file


def attach_adapter(lm):
    lm.requires_grad_(False)
    config = LoraConfig(r=8, lora_alpha=16, target_modules=["q_proj", "k_proj", "v_proj", "o_proj"])
    inject_adapter_in_model(config, lm.llm.model)
    return {name: p for name, p in lm.named_parameters() if p.requires_grad}


class VoiceAdapter:
    def __init__(self, lm):
        self.lm = lm
        self.params = None
        self.path = ""
        self.rng = None

    def select(self, path):
        # Инициализация слоёв LoRA потребляет случайные числа. Возвращаем
        # то же состояние генераторов, что и при первом синтезе этого типа.
        random.seed(124)
        np.random.seed(124)
        torch.manual_seed(124)
        if path and self.params is None:
            self.params = attach_adapter(self.lm)
            self.lm.eval()
            self.rng = torch.get_rng_state(), torch.cuda.get_rng_state() if torch.cuda.is_available() else None
        if path != self.path:
            if bool(path) != bool(self.path):
                for layer in self.lm.modules():
                    if isinstance(layer, BaseTunerLayer):
                        layer.enable_adapters(bool(path))
            if path:
                saved = load_file(path)
                if self.params.keys() != saved.keys():
                    raise ValueError("Адаптер не соответствует CosyVoice 3")
                with torch.no_grad():
                    for name, param in self.params.items():
                        param.copy_(saved[name])
            self.path = path
        if path:
            torch.set_rng_state(self.rng[0])
            if self.rng[1] is not None:
                torch.cuda.set_rng_state(self.rng[1])


def synthesize(model, reference, text, output):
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


def train(model, manifest, output, previous=""):
    lm = model.model.llm
    device = model.model.device
    del model.model.flow, model.model.hift
    lm.llm.model.config.use_cache = False
    params = attach_adapter(lm)
    with open(manifest, encoding="utf-8") as f:
        rows = json.load(f)
        batches = encode(model.frontend, rows)
    del model
    rng = random.Random(124)
    if any(row.get("validation") for row in rows):
        validation = [batch for row, batch in zip(rows, batches) if row.get("validation")]
        training = [batch for row, batch in zip(rows, batches) if not row.get("validation")]
    else:
        rng.shuffle(batches)
        holdout = min(30, max(2, len(batches) // 10))
        validation, training = batches[:holdout], batches[holdout:]
    holdout = len(validation)

    def evaluate():
        lm.eval()
        with torch.no_grad(), torch.random.fork_rng(devices=[device] if device.type == "cuda" else []):
            random.seed(124)
            torch.manual_seed(124)
            value = sum(lm(batch, device)["loss"].item() for batch in validation) / holdout
        if not math.isfinite(value):
            raise ValueError("Неконечная контрольная ошибка CosyVoice")
        return value

    baseline = None
    if previous:
        initial = {k: v.detach().clone() for k, v in params.items()}
        saved = load_file(previous)
        if saved.keys() != params.keys():
            raise ValueError("Предыдущий адаптер несовместим с CosyVoice")
        with torch.no_grad():
            for name, param in params.items():
                param.copy_(saved[name])
        baseline = evaluate()
        with torch.no_grad():
            for name, param in params.items():
                param.copy_(initial[name])
        del saved, initial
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
        score = evaluate()
        print(f"Проход {epoch}/3 · ошибка на {holdout} контрольных записях {score:.4f}", flush=True)
        if score < best:
            best = score
            save_file({n: p.detach().cpu().contiguous() for n, p in params.items()}, output)

    with open(output + ".scores.json", "w", encoding="utf-8") as f:
        json.dump({"baseline": baseline, "best": best, "validation": holdout}, f)


class CUDAUnavailable(RuntimeError):
    pass


def configure(device, budget):
    if device != "GPU":
        return
    if not torch.cuda.is_available():
        raise CUDAUnavailable("PyTorch не видит выбранную видеокарту NVIDIA")
    free, total = torch.cuda.mem_get_info()
    reserve = int(os.environ.get("GAME_DUBBING_VRAM_RESERVE_MIB", "1024")) * 2**20
    allowance = min(int(budget), free - reserve)
    if allowance <= 0:
        raise torch.cuda.OutOfMemoryError("Исчерпан бюджет видеопамяти CosyVoice")
    torch.cuda.set_per_process_memory_fraction(min(1.0, allowance / total))


def report_error(error):
    traceback.print_exception(error, file=sys.stderr)
    message = str(error)
    markers = ("cuda out of memory", "cudaerroroutofmemory", "cuda failure 2: out of memory",
               "cuda error: out of memory", "cuda_error_out_of_memory",
               "cublas_status_alloc_failed", "cudnn_status_alloc_failed")
    oom = sys.argv[3] == "GPU" and (isinstance(error, torch.cuda.OutOfMemoryError)
                                    or any(marker in message.lower() for marker in markers))
    print(json.dumps({"error": message or type(error).__name__, "oom": oom,
                      "unavailable": isinstance(error, CUDAUnavailable)}), file=replies, flush=True)


def thread_error(args):
    # CosyVoice декодирует токены в отдельном потоке. Ошибка в нём делает
    # полученную запись неполной, даже если основной поток ещё продолжает работу.
    report_error(args.exc_value)
    os._exit(1)


def serve(weights, device, budget):
    threading.excepthook = thread_error
    try:
        configure(device, budget)
        model = AutoModel(model_dir=weights, fp16=False)
        voice = VoiceAdapter(model.model.llm)
        print('{"ready":true}', file=replies, flush=True)
        for line in sys.stdin:
            request = json.loads(line)
            voice.select(request["adapter"])
            synthesize(model, request["reference"], request["text"], request["output"])
            print('{"ready":true}', file=replies, flush=True)
    except Exception as error:
        report_error(error)
        sys.exit(1)


mode, weights, device, budget, *args = sys.argv[1:]
torch.set_num_threads(int(os.environ.get("OMP_NUM_THREADS", "3")) if worker else 3)
if worker:
    serve(weights, device, budget)
else:
    configure(device, budget)
    model = AutoModel(model_dir=weights, fp16=False)
    random.seed(124)
    np.random.seed(124)
    torch.manual_seed(124)
    train(model, *args)
