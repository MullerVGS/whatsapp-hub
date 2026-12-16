// Botão de copiar: qualquer elemento com data-copiar copia o valor do atributo
// e mostra "Copiado" por um instante. A delegação no documento cobre também o
// que o htmx trocar depois.
(function () {
  'use strict';

  function copiarTexto(texto) {
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(texto);
    }
    return new Promise(function (ok, falha) {
      var area = document.createElement('textarea');
      area.value = texto;
      area.setAttribute('readonly', '');
      area.className = 'oculto-visual';
      document.body.appendChild(area);
      area.select();
      try {
        if (document.execCommand('copy')) ok(); else falha(new Error('cópia recusada'));
      } catch (e) {
        falha(e);
      } finally {
        area.remove();
      }
    });
  }

  function anunciar(texto) {
    var vivo = document.getElementById('anuncio');
    if (!vivo) return;
    vivo.textContent = '';
    setTimeout(function () { vivo.textContent = texto; }, 50);
  }

  function marcar(botao, texto, estado) {
    var rotulo = botao.querySelector('[data-copiar-rotulo]') || botao;
    if (!botao.dataset.rotuloOriginal) botao.dataset.rotuloOriginal = rotulo.textContent;
    clearTimeout(botao._copiarTempo);
    rotulo.textContent = texto;
    botao.dataset.estado = estado;
    anunciar(texto);
    botao._copiarTempo = setTimeout(function () {
      rotulo.textContent = botao.dataset.rotuloOriginal;
      delete botao.dataset.estado;
    }, 1600);
  }

  // O polling do htmx troca o bloco da sessão inteiro: o <details> do QR que
  // estava aberto continua aberto.
  var abertos = [];
  document.addEventListener('htmx:beforeSwap', function () {
    abertos = Array.prototype.map.call(document.querySelectorAll('details[id][open]'), function (d) { return d.id; });
  });
  document.addEventListener('htmx:afterSwap', function () {
    abertos.forEach(function (id) {
      var d = document.getElementById(id);
      if (d) d.open = true;
    });
  });

  // Filtro de lista: input[data-filtrar="#lista"] esconde os itens da lista
  // cujo data-nome não contém o texto (sem diferenciar caixa e acento).
  function semAcento(t) { return t.normalize('NFD').replace(/[\u0300-\u036f]/g, '').toLowerCase(); }
  document.addEventListener('input', function (ev) {
    var campo = ev.target.closest('[data-filtrar]');
    if (!campo) return;
    var lista = document.querySelector(campo.getAttribute('data-filtrar'));
    if (!lista) return;
    var busca = semAcento(campo.value.trim());
    Array.prototype.forEach.call(lista.querySelectorAll('[data-nome]'), function (item) {
      item.hidden = busca !== '' && semAcento(item.getAttribute('data-nome')).indexOf(busca) < 0;
    });
  });

  // Confirmação digitada: o botão [data-confirma="#campo"] só fica ativo
  // quando o campo tem exatamente a frase do data-frase dele. Sem JS o
  // servidor confere do mesmo jeito.
  function conferirFrase(botao) {
    var campo = document.querySelector(botao.getAttribute('data-confirma'));
    if (campo) botao.disabled = campo.value.trim() !== campo.getAttribute('data-frase');
  }
  Array.prototype.forEach.call(document.querySelectorAll('[data-confirma]'), conferirFrase);
  document.addEventListener('input', function (ev) {
    if (!ev.target.matches('[data-frase]')) return;
    Array.prototype.forEach.call(document.querySelectorAll('[data-confirma]'), conferirFrase);
  });

  document.addEventListener('click', function (ev) {
    var botao = ev.target.closest('[data-copiar]');
    if (!botao) return;
    ev.preventDefault();
    copiarTexto(botao.getAttribute('data-copiar')).then(
      function () { marcar(botao, 'Copiado', 'copiado'); },
      function () { marcar(botao, 'Não copiou', 'falhou'); }
    );
  });
})();
