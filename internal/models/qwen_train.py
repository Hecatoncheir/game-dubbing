"""Локальное обучение адаптера. Входные WAV и подписи отбирает Go."""
import gc
import json
import math
import os
import random
import re
import sys
from pathlib import Path

import gguf
import soundfile as sf
import torch
from dataset import TTSDataset
from peft import LoraConfig, get_peft_model, get_peft_model_state_dict
from qwen_tts import Qwen3TTSModel, Qwen3TTSTokenizer


def encode(weights, rows, device):
    tokenizer = Qwen3TTSTokenizer.from_pretrained(
        str(weights / "speech_tokenizer"), device_map=device
    )
    for row in rows:
        pcm, rate = sf.read(row["audio"], dtype="float32")
        codes = tokenizer.encode(pcm, sr=rate).audio_codes[0]
        row["audio_codes"] = codes.cpu().tolist()


def loss_for(model, batch):
    text_ids, codec_ids = batch["input_ids"].unbind(-1)
    talker = model.talker
    text = talker.model.text_embedding(text_ids)
    if hasattr(talker, "text_projection"):
        text = talker.text_projection(text)
    audio = talker.model.codec_embedding(codec_ids) * batch["codec_embedding_mask"]
    with torch.no_grad():
        audio[:, 6] = model.speaker_encoder(batch["ref_mels"].to(audio.dtype))
    embedded = text * batch["text_embedding_mask"] + audio
    codes, mask = batch["codec_ids"], batch["codec_mask"]
    for i, layer in enumerate(talker.code_predictor.get_input_embeddings(), 1):
        embedded = embedded + layer(codes[:, :, i]) * mask.unsqueeze(-1)
    result = talker(inputs_embeds=embedded[:, :-1], attention_mask=batch["attention_mask"][:, :-1],
                    output_hidden_states=True)
    # Цель сдвигается на один кадр ровно один раз.
    logits = result.logits.flatten(0, 1)
    main_loss = torch.nn.functional.cross_entropy(logits, batch["codec_0_labels"][:, 1:].reshape(-1))
    _, residual_loss = talker.forward_sub_talker_finetune(codes[mask], result.hidden_states[0][-1][mask[:, 1:]])
    return main_loss + residual_loss


def export(model, path):
    writer = gguf.GGUFWriter(str(path), arch="qwen3tts")
    writer.add_type(gguf.GGUFType.ADAPTER)
    writer.add_string(gguf.Keys.Adapter.TYPE, "lora")
    writer.add_float32(gguf.Keys.Adapter.LORA_ALPHA, 16.0)
    state = get_peft_model_state_dict(model, save_embedding_layers=False)
    if len(state) != 224:
        raise ValueError(f"Ожидалось 224 тензора LoRA, получено {len(state)}")
    for key, tensor in state.items():
        match = re.fullmatch(r"base_model\.model\.talker\.model\.layers\.(\d+)\.self_attn\.([qkvo])_proj\.lora_([AB])\.weight", key)
        if not match or not torch.isfinite(tensor).all() or not tensor.count_nonzero():
            raise ValueError(f"Некорректный тензор адаптера {key}")
        layer, proj, part = match.groups()
        proj = "output" if proj == "o" else proj
        writer.add_tensor(f"blk.{layer}.attn_{proj}.weight.lora_{part.lower()}", tensor.detach().cpu().half().numpy())
    writer.write_header_to_file()
    writer.write_kv_data_to_file()
    writer.write_tensors_to_file()
    writer.close()


def train(weights, manifest, output, budget):
    torch.manual_seed(230)
    rng = random.Random(230)
    torch.set_num_threads(3)
    device = "cuda:0" if budget else "cpu"
    if budget:
        free, total = torch.cuda.mem_get_info()
        reserved = int(os.environ.get("GAME_DUBBING_VRAM_RESERVE_MIB", "1024")) * 2**20
        allowance = min(budget, free - reserved)
        if allowance <= 0:
            raise RuntimeError("Недостаточно свободной видеопамяти для обучения")
        torch.cuda.set_per_process_memory_fraction(min(.58, allowance / total))
    rows = json.loads(manifest.read_text())
    rng.shuffle(rows)
    holdout = max(2, len(rows) // 10)
    reference = max(rows[holdout:], key=lambda row: row["seconds"])["audio"]
    for row in rows:
        row["ref_audio"] = reference
    print(f"Кодирование {len(rows)} образцов · {device}", flush=True)
    encode(weights, rows, device)
    gc.collect()
    if budget:
        torch.cuda.empty_cache()
    qwen = Qwen3TTSModel.from_pretrained(str(weights), device_map=device,
              dtype=torch.bfloat16 if budget and torch.cuda.is_bf16_supported() else torch.float32,
              attn_implementation="sdpa")
    adapter = LoraConfig(r=8, lora_alpha=16, lora_dropout=.05, bias="none",
                         target_modules=r"talker\.model\.layers\.\d+\.self_attn\.(q_proj|k_proj|v_proj|o_proj)")
    model = get_peft_model(qwen.model, adapter)
    data = TTSDataset(rows, qwen.processor, qwen.model.config)
    features = [data[i] for i in range(len(rows))]
    def batch(indices):
        merged = data.collate_fn([features[i] for i in indices])
        return {key: value.to(device) for key, value in merged.items()}
    params = [weight for weight in model.parameters() if weight.requires_grad]
    optimizer = torch.optim.AdamW(params, lr=4e-5)
    order = list(range(holdout, len(rows)))
    best = math.inf
    for epoch in range(1, 6):
        rng.shuffle(order)
        model.train()
        for start in range(0, len(order), 2):
            optimizer.zero_grad(set_to_none=True)
            loss = loss_for(model, batch(order[start:start+2]))
            if not torch.isfinite(loss):
                raise ValueError("Ошибка обучения перестала быть конечной")
            loss.backward()
            torch.nn.utils.clip_grad_norm_(params, 1.0)
            optimizer.step()
        model.eval()
        with torch.no_grad():
            validation = sum(loss_for(model, batch([i])).item() for i in range(holdout)) / holdout
        print(f"Проход {epoch}/5 · ошибка на {holdout} контрольных записях {validation:.3f}", flush=True)
        if validation < best:
            export(model, output)
            best = validation
    if not math.isfinite(best):
        raise ValueError("Не удалось проверить обученный адаптер")


if __name__ == "__main__":
    train(*(Path(arg) for arg in sys.argv[1:4]), int(sys.argv[4]))
