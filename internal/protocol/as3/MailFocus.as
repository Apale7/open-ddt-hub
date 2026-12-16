package ddthub {
    import flash.display.DisplayObjectContainer;
    import flash.display.Stage;
    import flash.events.FocusEvent;
    import flash.text.TextField;

    // Compile with ASC -AS3 -strict and playerglobal ABC imports.
    public final class MailFocus {
        public static function install(stage:Stage):void {
            if (stage) stage.addEventListener(FocusEvent.FOCUS_IN, onFocus, true);
        }

        // WritingView disables mouse input even when checking paid mail, then
        // focuses the inner TextField. Restore the control on that first focus.
        private static function onFocus(event:FocusEvent):void {
            var field:TextField = event.target as TextField;
            if (!field) return;
            try {
                var input:Object = field.parent;
                if (!input || !("stylename" in input) || input.stylename !== "email.moneyInput"
                    || input.textField !== field || input.enable !== false) return;

                var content:DisplayObjectContainer = input.parent;
                if (!content) return;
                for (var i:int = 0; i < content.numChildren; i++) {
                    var button:Object = content.getChildAt(i);
                    if ("stylename" in button && button.stylename === "email.payForBtn") {
                        if (button.selected === true && button.enable === true) input.enable = true;
                        return;
                    }
                }
            } catch (ignored:Error) {
                // Unfamiliar game controls must not interrupt focus dispatch.
            }
        }
    }
}
