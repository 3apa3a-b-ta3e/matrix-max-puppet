# Security

[По-русски](#безопасность)

## Reporting a vulnerability

Please report it privately: on GitHub, open the
[Security tab](https://github.com/3apa3a-b-ta3e/matrix-max-puppet/security) of this repository and choose
**Report a vulnerability**. Only the maintainer sees the report, and we can talk about it and prepare the fix
there. If that button isn't there, open an issue that only says that you have found a security problem, without
any details, and you'll get a private way to send them.

Helpful to know:

- the bridge's version (`matrix-max-puppet --version`);
- what an attacker needs (a MAX account, a Matrix account on this server or on another one, …) and what they
  gain;
- how to reproduce it. Leave out tokens, phone numbers and other people's messages. Look through logs before
  you attach them, `trace` logs above all.

There's no promised response time and no bounty. A fix comes as a new release, with the problem described in
the [changelog](CHANGELOG.md), and with your name if you like.

Problems in MAX itself, Synapse, Element or mautrix-go belong to those projects. If you aren't sure, report them
here.

## Supported versions

Only the [newest release](https://github.com/3apa3a-b-ta3e/matrix-max-puppet/releases/latest) gets fixes.

## What has to stay secret

| What | Whoever has it can |
|---|---|
| The bridge's **database** | use the MAX accounts of everyone who has logged in: it has their session tokens, which MAX takes without a password or an SMS code |
| **Backups** of the database | the same. They're as sensitive as the database itself: encrypt them, and keep them where only you can read them |
| `config.yaml` and `registration.yaml` | act as the bridge, and with `double_puppet.secrets` as every user of the homeserver. With `encryption.pickle_key` and the database, also read encrypted rooms |
| Logs at the level `trace` | read messages, names and phone numbers |

Keep the bridge's directory readable for you and the bridge only.

If someone may have got hold of the database or a backup: end the bridge's session in MAX, in the list of devices
in the app's settings, then log in again with the bridge. That makes the old token useless.

## What to expect

- Messages are bridged, so the server that runs the bridge sees them, also when the Matrix rooms are encrypted,
  and so does MAX.
- Tokens, passwords, SMS codes and the phone number of a login aren't meant to get into logs, whatever the level.
  If you see one, please report it.
- The bridge takes the certificates of the Russian Trusted Root CA for MAX's servers only, never for others.

---

# Безопасность

## Как сообщить об уязвимости

Пожалуйста, сообщайте не публично: откройте на GitHub
[вкладку Security](https://github.com/3apa3a-b-ta3e/matrix-max-puppet/security) этого репозитория и выберите
**Report a vulnerability**. Сообщение увидит только автор моста; там же можно всё обсудить и подготовить
исправление. Если такой кнопки нет, создайте issue, где будет сказано только, что вы нашли проблему безопасности,
без подробностей, — и вам предложат, куда их прислать.

Что полезно указать:

- версию моста (`matrix-max-puppet --version`);
- что нужно атакующему (учётная запись MAX, учётная запись Matrix на этом или другом сервере…) и что он получает;
- как это воспроизвести. Не присылайте токены, номера телефонов и чужие сообщения. Просмотрите
  журнал, прежде чем его прикладывать, особенно уровня `trace`.

Срок ответа не обещаем, вознаграждений нет. Исправление выходит в новой версии с описанием проблемы в
[списке изменений](CHANGELOG.md) и, если хотите, с вашим именем.

Исправления получает только [последняя версия](https://github.com/3apa3a-b-ta3e/matrix-max-puppet/releases/latest).

## Что нужно хранить в секрете

| Что | Что с этим можно сделать |
|---|---|
| **База данных** моста | пользоваться учётными записями MAX всех, кто вошёл через мост: в ней лежат токены сеансов, а по ним MAX пускает без пароля и кода из SMS |
| **Резервные копии** базы | то же самое. Они так же секретны, как сама база: шифруйте их и храните там, где их можете прочитать только вы |
| `config.yaml` и `registration.yaml` | действовать от имени моста, а с `double_puppet.secrets` — от имени всех пользователей сервера Matrix; с `encryption.pickle_key` и базой — ещё и читать зашифрованные комнаты |
| Журнал уровня `trace` | читать сообщения, имена и номера телефонов |

Каталог моста должны читать только вы и сам мост.

Если база или копия могла попасть в чужие руки, завершите сеанс моста в MAX (список устройств в настройках
приложения) и войдите через мост заново: старый токен после этого бесполезен.
