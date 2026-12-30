# anefo

Builds React Native apps on your own machine. One small program, without lanes to write.

```
curl -fsSL https://raw.githubusercontent.com/anefo/anefo/main/install.sh | sh
```

Then, in the folder of your app:

```
anefo init   # once, creates anefo.json
anefo        # choose what to build
```

`init` finds your package manager, flavors, schemes and env files, and asks only when something is unclear.

## What it does

- Installs the packages and the pods, runs Gradle and Xcode, and gives you the app.
- When only JavaScript has changed, it puts that into the last app, in seconds. If anything else is different, it says what, and builds everything. `anefo --full` always builds everything.
- After each full build it proves that this shortcut gives the same app for your project, and compares every file. If not, it does not use it.
- When a build fails, it shows the error, and not 5,000 lines of log.

## In CI, scripts and AI agents

```
anefo build --project . --environment staging --platforms android,ios
```

The result is JSON, with the path of each app and its log. The exit code is 0 when it worked, 1 when a build failed, and 2 when the request was wrong.

## What it needs

- Bare React Native, so a project with its own `android` and `ios` folders
- macOS or Linux, and a Mac with Xcode for iOS
- What your app needs to build anyway: Node, the Android SDK, CocoaPods

## Not there yet

- Apps for a real iPhone, because they need signing. iOS apps are for the simulator
- Signing, and sending an app to the stores
- Windows

## Update or remove it

Run the first command again to update. To remove it, delete the file that `which anefo` shows, and `.anefo` in your project.

## How it is made

`anefo` puts bricks together, and each has a repo of its own: `runner` builds the apps, and `rebundle` puts new JavaScript into a finished app. Their code is in `vendor`.

## License

MIT
