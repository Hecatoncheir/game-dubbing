"""Локальный Fish S2 Pro. В памяти остаётся одна модель и LoRA текущего персонажа."""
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
from accelerate import init_empty_weights
from safetensors.torch import load_file
from scipy.signal import resample_poly
from torch import nn
from torch.nn import functional as F
from fish_speech.conversation import Conversation, Message, TextPart, VQPart
from fish_speech.models.text2semantic import inference as api
from fish_speech.models.text2semantic.llama import DualARTransformer, _remap_fish_qwen3_omni_keys

mode, directory, requested_device, budget, *args = sys.argv[1:]
weights = Path(directory)
device = 'cuda' if requested_device == 'GPU' else 'cpu'
dtype = torch.bfloat16


def configure():
    torch.set_num_threads(int(os.environ.get('OMP_NUM_THREADS', '6')))
    if device == 'cuda':
        if not torch.cuda.is_available():
            raise RuntimeError('PyTorch не видит видеокарту NVIDIA')
        free, total = torch.cuda.mem_get_info()
        reserve = int(os.environ.get('GAME_DUBBING_VRAM_RESERVE_MIB', '1024')) * 2**20
        allowance = min(int(budget), free - reserve)
        if allowance < 4 * 2**30:
            raise torch.cuda.OutOfMemoryError('Исчерпан бюджет видеопамяти Fish S2 Pro')
        torch.cuda.set_per_process_memory_fraction(min(1., allowance / total))


class Residual(nn.Module):
    """Поправка ранга 8 к проекции внимания акустического декодера."""
    def __init__(self, base):
        super().__init__()
        self.base = base
        self.a = nn.Parameter(torch.empty(8, base.in_features, device=device))
        self.b = nn.Parameter(torch.zeros(base.out_features, 8, device=device))
        nn.init.kaiming_uniform_(self.a, a=math.sqrt(5))
        self.gain = 1.0
        self.enabled = False

    def forward(self, x):
        y = self.base(x)
        if self.enabled:
            y = y + (2 * self.gain * F.linear(F.linear(x.float(), self.a), self.b)).to(y.dtype)
        return y


def acoustic_parameters(model):
    return {k: v for k, v in model.named_parameters() if v.requires_grad}


def select_adapter(model, path):
    params = acoustic_parameters(model)
    if path:
        tensors = load_file(str(path))
        if tensors.keys() != params.keys():
            raise ValueError('Несовместимая LoRA Fish S2 Pro')
        with torch.no_grad():
            for name, value in tensors.items():
                if value.shape != params[name].shape or not torch.isfinite(value).all():
                    raise ValueError('Повреждённая LoRA Fish S2 Pro')
                params[name].copy_(value)
    for module in model.modules():
        if isinstance(module, Residual):
            module.enabled = bool(path)


def load_model():
    with init_empty_weights():
        model = DualARTransformer.from_pretrained(str(weights), load_weights=False, max_length=2048)
    state = {}
    for path in sorted(weights.glob('model-*.safetensors')):
        state.update(load_file(path))
    model.load_state_dict(_remap_fish_qwen3_omni_keys(state), strict=True, assign=True)
    del state
    # На CPU веса BF16 остаются отображением исходных файлов. Преобразование
    # в FP32 с последующим квантованием создавало несколько копий модели в ОЗУ.
    if device == 'cuda':
        import bitsandbytes as bnb
        for layer in model.layers:
            for parent in (layer.attention, layer.feed_forward):
                for name, mod in list(parent.named_children()):
                    if isinstance(mod, nn.Linear):
                        quant = bnb.nn.Linear4bit(mod.in_features, mod.out_features, bias=False,
                                                  compute_dtype=dtype, quant_type='nf4', device='meta')
                        quant.weight = bnb.nn.Params4bit(mod.weight.detach(), requires_grad=False, quant_type='nf4')
                        setattr(parent, name, quant.to(device))
            for norm in (layer.ffn_norm, layer.attention_norm, layer.attention.q_norm, layer.attention.k_norm):
                norm.to(device=device, dtype=dtype)
        for name, child in model.named_children():
            if name != 'layers':
                child.to(device=device, dtype=dtype)
        for name, buf in model.named_buffers(recurse=False):
            setattr(model, name, buf.to(device))
    model.eval().requires_grad_(False)
    for layer in model.fast_layers:
        for name in ('wqkv', 'wo'):
            setattr(layer.attention, name, Residual(getattr(layer.attention, name)))
    return model


def load_codec(target_device, precision):
    from hydra.utils import instantiate
    from omegaconf import OmegaConf

    config = Path(api.__file__).resolve().parents[2] / 'configs' / 'modded_dac_vq.yaml'
    codec = instantiate(OmegaConf.load(config))
    state = torch.load(weights / 'codec.pth', map_location='cpu', mmap=True, weights_only=True)
    state = state.get('state_dict', state)
    if any(k.startswith('generator.') for k in state):
        state = {k.removeprefix('generator.'): v for k, v in state.items() if k.startswith('generator.')}
    # В файле сохранены также маски, которые текущий кодек вычисляет сам.
    state = {k: v for k, v in state.items() if not k.endswith(('.freqs_cis', '.causal_mask'))}
    codec.load_state_dict(state, assign=True)
    # Оконное внимание кодека строит свою маску по длине сигнала при каждом вызове.
    # Родительская матрица 32768 × 32768 не участвует в этом пути.
    from fish_speech.models.dac.modded_dac import WindowLimitedTransformer
    for module in codec.modules():
        if isinstance(module, WindowLimitedTransformer):
            module.causal_mask = None
    return codec.eval().to(device=target_device, dtype=precision)


def encode(codec, path):
    signal, rate = sf.read(path, dtype='float32', always_2d=True)
    divisor = math.gcd(rate, codec.sample_rate)
    signal = resample_poly(signal.mean(1), codec.sample_rate // divisor, rate // divisor)
    with torch.no_grad():
        param = next(codec.parameters())
        codes, lengths = codec.encode(torch.from_numpy(signal)[None, None].to(param),
                                      torch.tensor([len(signal)], device=param.device))
    return codes[0, :, :lengths[0]].cpu().contiguous()


def prompt(model, text, transcript='', reference=None):
    parts = [TextPart(text='convert the provided text to speech')]
    if reference is not None:
        parts = [TextPart(text='convert the provided text to speech reference to the following:\n\nText:\n'
                          + '<|speaker:0|>' + transcript + '\n\nSpeech:\n'), VQPart(codes=reference)]
    conv = Conversation([Message(role='system', parts=parts),
                         Message(role='user', parts=[TextPart(text='<|speaker:0|>'+text)]),
                         Message(role='assistant', parts=[], modality='voice', add_im_end=False)])
    tokens, _, _ = conv.encode_for_inference(model.tokenizer, num_codebooks=model.config.num_codebooks)
    return tokens.to(device)


def synthesize(model, codec, req):
    # У полного адаптера тихая реплика может перейти в обычный голос.
    # Меньшая поправка сохраняет шёпот из образца.
    gain = 0.65 if '[whisper]' in req['text'].lower() else 1.0
    for layer in model.fast_layers:
        layer.attention.wqkv.gain = layer.attention.wo.gain = gain
    ref = encode(codec, req['reference'])
    tokens = prompt(model, req['text'], req['transcript'], ref)
    limit = min(1500, max(96, len(req['text']) * 4), model.config.max_seq_len - tokens.shape[-1])
    if limit < 3:
        raise ValueError('Образец и текст слишком длинные для окна Fish S2 Pro')
    end = model.tokenizer.get_token_id(api.IM_END_TOKEN)
    with torch.inference_mode():
        for seed in (124, 125):
            torch.manual_seed(seed)
            generated = api.generate(model=model, prompt=tokens, max_new_tokens=limit, audio_masks=None,
                                     audio_parts=None, top_p=.8, top_k=30, temperature=.8)
            codes = generated[1:, tokens.shape[-1]:-1].cpu()
            if codes.numel() and generated[0, -1].item() == end:
                break
        else:
            raise ValueError('Fish S2 Pro не завершила фразу в пределах окна синтеза')
        y = api.decode_to_audio(codes, codec).float().cpu().numpy()
    if not np.isfinite(y).all() or np.max(np.abs(y)) < .0001:
        raise ValueError('Fish S2 Pro вернула пустой дубль')
    sf.write(req['output'], np.clip(y, -1, 1), codec.sample_rate, subtype='PCM_16')


def serve():
    configure()
    codec = load_codec('cpu', torch.float32)
    model = load_model()
    active = None
    print('{"ready":true}', file=replies, flush=True)
    for line in sys.stdin:
        req = json.loads(line)
        if active != req['adapter']:
            select_adapter(model, req['adapter'])
            active = req['adapter']
        synthesize(model, codec, req)
        print('{"ready":true}', file=replies, flush=True)


if mode == 'serve':
    try:
        serve()
    except Exception as e:
        traceback.print_exc()
        print(json.dumps({'error':str(e), 'oom':isinstance(e,torch.cuda.OutOfMemoryError),
                          'unavailable':device == 'cuda' and not torch.cuda.is_available()}), file=replies, flush=True)
        sys.exit(1)
