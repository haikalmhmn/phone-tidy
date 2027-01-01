# Phone Tidy

A small Windows app that finds an Android phone on your Wi-Fi, backs it up, and helps turn off or remove the apps you don't want. No root needed.

**[Download the latest version](../../releases/latest)**: get `PhoneTidy.zip`, extract it somewhere permanent and open `PhoneTidy.exe`. It updates itself after that.

- **Apps:** every app is labelled suggested, read first, risky or protected. The phone's vital apps, and the keyboard, home screen, phone and messages apps in use, can't be touched.
- **Undo:** every change is written down first and can be reversed. Removed apps come back without their old data.
- **Backup:** copies photos, files and app installers, and can copy missing files back. It can't read data inside apps, such as chats.
- **Tools:** health report, temporary file cleaner, big file mover, app installer and screenshots.

Android 11 or newer pairs over Wi-Fi. Older phones need a USB cable first.

Settings and the undo list are in `%LOCALAPPDATA%\PhoneTidy`. Use at your own risk, and back up first.

## Building

`go test .` needs Python 3 and toybox. Raise the number in `VERSION` on `main` to test, build and publish a release.

## Licence

GPL-3.0. The app list in `data/` comes from [Universal Android Debloater Next Generation](https://github.com/Universal-Debloater-Alliance/universal-android-debloater-next-generation) by the Universal Debloater Alliance.
